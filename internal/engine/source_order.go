package engine

import (
	"bufio"
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
)

// A source may use a different collation or arbitrary ordering across HTTP
// pages. Sort bounded runs, then merge them, before handing data to the rules.
// One private file holds each merge pass. Integer-key SQL streams bypass sorting.
const sourceRunSize = 1024
const sourceRunBytes = 8 << 20
const maxMergeInputs = 16

type sourceItem struct {
	row RawRow
	key []any
}

type sourceOrder []Field

func (order sourceOrder) item(row RawRow) (sourceItem, error) {
	key := make([]any, len(order))
	for i, f := range order {
		raw := row[f.ID]
		if raw == nil {
			// Registered fields are never required, so a null key value is kept
			// and ordered after every value.
			key[i] = nil
			continue
		}
		v, ok := normalized(f.Type, raw)
		if !ok {
			return sourceItem{}, sourceConfigurationError("源行的稳定键不符合登记契约")
		}
		key[i] = v
	}
	return sourceItem{row: row, key: key}, nil
}

type sortedSource struct {
	order       sourceOrder
	buffer      []sourceItem
	file        *os.File
	runs        []*io.SectionReader
	linkedName  string
	bufferBytes int
}

func (s *sortedSource) close() {
	if s.file != nil {
		s.file.Close()
		if s.linkedName != "" {
			_ = os.Remove(s.linkedName)
		}
	}
}

func (s *sortedSource) sortBuffer() {
	slices.SortStableFunc(s.buffer, func(a, b sourceItem) int { return compareKey(s.order, a.key, b.key) })
}

func (s *sortedSource) writeRun(write func(func(sourceItem) error) error) error {
	if s.file == nil {
		f, err := os.CreateTemp("", "rulehub-source-*")
		if err != nil {
			return err
		}
		s.file = f
		// Unlink immediately on systems that support anonymous open files.
		if err := os.Remove(f.Name()); err != nil {
			s.linkedName = f.Name()
		}
	}
	start, err := s.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(s.file)
	encoder := json.NewEncoder(w)
	if err := write(func(item sourceItem) error { return encoder.Encode(item.row) }); err != nil {
		return err
	}
	if err := w.Flush(); err != nil {
		return err
	}
	end, err := s.file.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	s.runs = append(s.runs, io.NewSectionReader(s.file, start, end-start))
	return nil
}

func (s *sortedSource) spill() error {
	s.sortBuffer()
	err := s.writeRun(func(write func(sourceItem) error) error {
		for _, item := range s.buffer {
			if err := write(item); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	clear(s.buffer)
	s.buffer = s.buffer[:0]
	s.bufferBytes = 0
	return nil
}

type sourceRun struct {
	decoder *json.Decoder
	item    sourceItem
}

func (r *sourceRun) advance(order sourceOrder) error {
	var row RawRow
	if err := r.decoder.Decode(&row); err != nil {
		return err
	}
	item, err := order.item(row)
	r.item = item
	return err
}

type runHeap struct {
	order sourceOrder
	runs  []*sourceRun
}

func (h runHeap) Len() int { return len(h.runs) }
func (h runHeap) Less(i, j int) bool {
	return compareKey(h.order, h.runs[i].item.key, h.runs[j].item.key) < 0
}
func (h runHeap) Swap(i, j int) { h.runs[i], h.runs[j] = h.runs[j], h.runs[i] }
func (h *runHeap) Push(v any)   { h.runs = append(h.runs, v.(*sourceRun)) }
func (h *runHeap) Pop() any {
	last := len(h.runs) - 1
	r := h.runs[last]
	h.runs[last] = nil
	h.runs = h.runs[:last]
	return r
}

func (s *sortedSource) emit(ctx context.Context, visit func(sourceItem) error) error {
	if len(s.runs) == 0 {
		s.sortBuffer()
		for _, item := range s.buffer {
			if err := visit(item); err != nil {
				return err
			}
		}
		return nil
	}
	if len(s.buffer) > 0 {
		if err := s.spill(); err != nil {
			return err
		}
	}
	// Each decoder retains its current row. Limit concurrent decoders for large
	// or wide sources and release the previous pass's file after each merge.
	for len(s.runs) > maxMergeInputs {
		previous := sortedSource{order: s.order, file: s.file, linkedName: s.linkedName, runs: s.runs}
		s.file, s.linkedName, s.runs = nil, "", nil
		var mergeErr error
		for runs := range slices.Chunk(previous.runs, maxMergeInputs) {
			mergeErr = s.writeRun(func(write func(sourceItem) error) error {
				return mergeSourceRuns(ctx, s.order, runs, write)
			})
			if mergeErr != nil {
				break
			}
		}
		previous.close()
		if mergeErr != nil {
			return mergeErr
		}
	}
	return mergeSourceRuns(ctx, s.order, s.runs, visit)
}

func mergeSourceRuns(ctx context.Context, order sourceOrder, runs []*io.SectionReader, visit func(sourceItem) error) error {
	h := runHeap{order: order, runs: make([]*sourceRun, 0, len(runs))}
	for _, section := range runs {
		decoder := json.NewDecoder(section)
		decoder.UseNumber()
		r := &sourceRun{decoder: decoder}
		if err := r.advance(order); err != nil {
			return err
		}
		h.runs = append(h.runs, r)
	}
	heap.Init(&h)
	for h.Len() > 0 {
		if err := ctx.Err(); err != nil {
			return queryError(err)
		}
		r := h.runs[0]
		if err := visit(r.item); err != nil {
			return err
		}
		err := r.advance(order)
		switch {
		case errors.Is(err, io.EOF):
			heap.Pop(&h)
		case err != nil:
			return err
		default:
			heap.Fix(&h, 0)
		}
	}
	return nil
}

// WalkSourceRows emits authorized rows in the engine's global stable-key order.
// knownOrder may be set only when the connector's ordering is known to match.
// A producer or visitor failure aborts the entire scan.
func WalkSourceRows(ctx context.Context, table Table, orgs []string, knownOrder bool, read func(func(RawRow) error) error, visit func(RawRow) error) error {
	order := make(sourceOrder, 0, len(table.SortKeyFieldIDs))
	fields := fieldTypes(Config{}, table)
	for _, id := range table.SortKeyFieldIDs {
		f, ok := fields[id]
		if !ok || !supportedType(f.Type) || f.Type == "stringList" {
			return sourceConfigurationError("结果表的排序键无效")
		}
		order = append(order, f)
	}
	if len(order) == 0 {
		return sourceConfigurationError("结果表缺少稳定排序键")
	}
	s := sortedSource{order: order}
	defer s.close()
	var last []any
	emit := func(item sourceItem) error {
		if err := ctx.Err(); err != nil {
			return queryError(err)
		}
		if last != nil {
			cmp := compareKey(order, last, item.key)
			if (!table.NonUniqueSortKey && cmp >= 0) || (table.NonUniqueSortKey && cmp > 0) {
				return sourceConfigurationError("源端稳定键重复或顺序不符合登记契约")
			}
		}
		last = item.key
		return visit(item.row)
	}
	err := read(func(row RawRow) error {
		if err := ctx.Err(); err != nil {
			return queryError(err)
		}
		if table.OrganizationFieldID != "" {
			org, ok := row[table.OrganizationFieldID].(string)
			// A row whose organization value is missing or null belongs to no
			// authorized scope, so it is skipped instead of failing the scan.
			if !ok || !slices.Contains(orgs, org) {
				return nil
			}
		}
		item, err := order.item(row)
		if err != nil {
			return err
		}
		if knownOrder {
			return emit(item)
		}
		size := 64 * len(row)
		for _, v := range row {
			if str, ok := v.(string); ok {
				size += len(str)
			}
		}
		if len(s.buffer) == sourceRunSize || len(s.buffer) > 0 && size+s.bufferBytes > sourceRunBytes {
			if err := s.spill(); err != nil {
				return err
			}
		}
		s.bufferBytes += size
		s.buffer = append(s.buffer, item)
		return nil
	})
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return queryError(err)
	}
	return s.emit(ctx, emit)
}
