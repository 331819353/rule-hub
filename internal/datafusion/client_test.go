package datafusion

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// socketPeer 使用一次性 Unix 套接字模拟协议异常，不启动数据库或第二个执行引擎。
func socketPeer(t *testing.T, serve func(net.Conn, *frames)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "engine.sock")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(3 * time.Second))
		var request [1]byte
		if _, err := io.ReadFull(conn, request[:]); err != nil || request[0] != 'Q' {
			return
		}
		serve(conn, &frames{w: bufio.NewWriter(conn), r: bufio.NewReader(conn)})
	}()
	return path
}

// TestEncodingAbortsWithoutEnd 编码在 E 帧之前失败必须立即断开，不能双方都等对方发送下一帧。
func TestEncodingAbortsWithoutEnd(t *testing.T) {
	closed := make(chan struct{})
	path := socketPeer(t, func(conn net.Conn, f *frames) {
		f.frame('A', nil)
		f.w.Flush()
		io.Copy(io.Discard, conn)
		close(closed)
	})
	failure := errors.New("encode")
	err := Execute(t.Context(), Options{Socket: path, Timeout: 2 * time.Second}, Plan{}, []func(io.Writer) error{func(io.Writer) error { return failure }}, &Report{}, nil)
	if !errors.Is(err, failure) {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("未断开写入失败的连接")
	}
}

// TestAdmissionAndCompletion 超时、队满、结束帧缺失时均须失败，未获得名额时不能调用编码器。
func TestAdmissionAndCompletion(t *testing.T) {
	for _, kind := range []string{"timeout", "busy", "truncated"} {
		t.Run(kind, func(t *testing.T) {
			path := socketPeer(t, func(conn net.Conn, f *frames) {
				switch kind {
				case "timeout":
					io.Copy(io.Discard, conn)
				case "busy":
					f.frame('X', []byte(`{"kind":"busy","message":"sensitive"}`))
					f.w.Flush()
				case "truncated":
					f.frame('A', nil)
					f.w.Flush()
					f.next()
					f.next()
					f.frame('C', []byte("{}"))
					f.frame('R', []byte("partial"))
					f.w.Flush()
				}
			})
			encoded := false
			deadline := time.Second
			if kind == "timeout" {
				deadline = 50 * time.Millisecond
			}
			err := Execute(t.Context(), Options{Socket: path, Timeout: deadline}, Plan{}, []func(io.Writer) error{func(io.Writer) error { encoded = true; return nil }}, &Report{}, func(Reply) (func(int, io.Reader) error, error) {
				return func(_ int, r io.Reader) error { _, e := io.Copy(io.Discard, r); return e }, nil
			})
			if err == nil || encoded != (kind == "truncated") || strings.Contains(err.Error(), "sensitive") {
				t.Fatal(encoded, err)
			}
			if kind == "timeout" && !errors.Is(err, context.DeadlineExceeded) || kind == "busy" && !strings.Contains(err.Error(), "繁忙") {
				t.Fatal(err)
			}
		})
	}
}

// TestHealthDuringQueue 在专用测试实例上占满业务名额，核对探针可查询、排队超时可取消、释放后仍可继续接收。
func TestHealthDuringQueue(t *testing.T) {
	if os.Getenv("RULEHUB_TEST_DATAFUSION_QUEUE") != "1" {
		t.Skip("requires isolated two-worker instance")
	}
	path := os.Getenv("RULEHUB_TEST_DATAFUSION_SOCKET")
	if path == "" {
		t.Fatal("missing test socket")
	}
	t.Setenv("RULEHUB_DATAFUSION_SOCKET", path)
	reserve := func() net.Conn {
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := conn.Write([]byte{'Q'}); err != nil {
			t.Fatal(err)
		}
		var head [5]byte
		if _, err := io.ReadFull(conn, head[:]); err != nil || head != [5]byte{'A'} {
			t.Fatal(head, err)
		}
		return conn
	}
	first := reserve()
	second := reserve()
	err := Execute(t.Context(), Options{Socket: path, Timeout: 80 * time.Millisecond}, Plan{}, nil, &Report{}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	done := make(chan error, 4)
	for range 4 {
		go func() { done <- Probe(t.Context()) }()
	}
	for range 4 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	first.Close()
	second.Close()
	reserve().Close()
}
