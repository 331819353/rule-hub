package platform

import (
	"cmp"
	"context"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"rulehub/internal/engine"
)

// 图表文字一律使用中文。来源字段常以英文或拼音缩写登记（如 YLWCL），依次从三处取得中文名称：
// 数据集登记的业务名称、来源数据库的字段注释、常用业务词汇。都没有时保留原字段名，并在说明中提示补充。

// chartName 是字段的中文名称，以及注释或登记中写明的单位。
type chartName struct{ Name, Unit string }

// chartNames 以小写字段名为键。
type chartNames map[string]chartName

const (
	// commentTTL 是字段注释的缓存时间；读取失败时只缓存 commentRetry，避免来源恢复后仍显示英文。
	commentTTL   = 10 * time.Minute
	commentRetry = time.Minute
	// commentBudget 是为图表读取字段注释的总时限，超时改用词汇翻译，不耽误出图。
	commentBudget = 5 * time.Second
	// chartNameRunes 是字段注释作为图表名称时的最大字数，更长的是说明文字而不是名称。
	chartNameRunes = 20
)

// commentCache 缓存各数据表的字段注释，键包含组织与结构修订。
type commentCache struct {
	mu    sync.Mutex
	items map[string]commentEntry
}

type commentEntry struct {
	columns map[string]string
	expires time.Time
}

// get 返回未过期的注释。
func (c *commentCache) get(key string) (map[string]string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.items[key]
	return entry.columns, ok && time.Now().Before(entry.expires)
}

// put 写入注释并清除过期条目，避免修订不断增加时占用内存。
func (c *commentCache) put(key string, columns map[string]string, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.items == nil {
		c.items = map[string]commentEntry{}
	}
	for k, entry := range c.items {
		if now.After(entry.expires) {
			delete(c.items, k)
		}
	}
	c.items[key] = commentEntry{columns, now.Add(ttl)}
}

var (
	// latinRun 匹配名称中的一段英文字段名，如「目标_SALESTARGET」中的 SALESTARGET。
	latinRun = regexp.MustCompile(`[A-Za-z][A-Za-z0-9_]*`)
	// trailingUnit 匹配名称末尾括号中的单位或补充说明，如「月累计完成率(%)」。
	trailingUnit = regexp.MustCompile(`^(.*?)\s*[(（]([^()（）]*)[)）]\s*$`)
	// chartUnit 是可作为单位显示的文字，括号中的其他内容是说明。
	chartUnit = regexp.MustCompile(`^(?:%|百分点|(?:千|万|百万|千万|亿)?(?:元|美元|人|人次|件|台|套|单|笔|户|吨|个)|平方米|㎡|天|小时|分钟|次|条|家|床日|倍|元/[^\s，,；;]{1,5})$`)
	// underscoreHan 匹配汉字两侧的下划线，它们只是拼接字段名时的分隔。
	underscoreHan = regexp.MustCompile(`(\p{Han})_+|_+(\p{Han})`)
)

// hasHan 判断文字是否含汉字。
func hasHan(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Han, r) })
}

// splitUnit 分开名称与末尾括号中的单位；括号内是说明时一并去掉，不当作单位。
func splitUnit(text string) (string, string) {
	m := trailingUnit.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil || strings.TrimSpace(m[1]) == "" {
		return strings.TrimSpace(text), ""
	}
	first := strings.TrimSpace(strings.FieldsFunc(m[2]+" ", func(r rune) bool { return strings.ContainsRune("，,；;、", r) })[0])
	if chartUnit.MatchString(first) {
		return strings.TrimSpace(m[1]), first
	}
	return strings.TrimSpace(m[1]), ""
}

// commentName 由字段注释取得名称与单位：只取第一个分句，过长或没有汉字的不采用。
func commentName(comment string) (chartName, bool) {
	name, unit := splitUnit(comment)
	if i := strings.IndexAny(name, "，,；;。：:\n"); i > 0 {
		name, _ = splitUnit(name[:i])
	}
	if !hasHan(name) || len([]rune(name)) > chartNameRunes {
		return chartName{}, false
	}
	return chartName{name, unit}, true
}

// translate 返回一段英文字段名的中文名称，找不到时第二个返回值为假。
func (names chartNames) translate(field string) (chartName, bool) {
	if n, ok := names[strings.ToLower(field)]; ok && n.Name != "" {
		return n, true
	}
	if chartAcronyms[strings.ToUpper(field)] {
		return chartName{Name: field}, true
	}
	name, ok := glossaryName(field)
	return chartName{Name: name}, ok
}

// label 返回一列在数据表中的名称：英文字段名逐段译为中文，保留名称中的单位与说明；翻译不出的部分沿用原文。
func (names chartNames) label(c engine.Column) string {
	raw := cmp.Or(strings.TrimSpace(c.Label), c.Field)
	if !hasHan(raw) {
		if n, ok := names.translate(c.Field); ok {
			return n.Name
		}
	}
	translated := false
	text := latinRun.ReplaceAllStringFunc(raw, func(run string) string {
		field := strings.Trim(run, "_")
		n, ok := names.translate(field)
		if !ok || n.Name == field {
			return run
		}
		translated = true
		return strings.Replace(run, field, n.Name, 1)
	})
	if !translated {
		return raw
	}
	return underscoreHan.ReplaceAllString(text, "$1$2")
}

// of 返回一列在图表中的名称与单位。名称里夹带的英文字段名逐段翻译；翻译不出的保留原文并返回假。
func (names chartNames) of(c engine.Column) (chartName, bool) {
	raw := cmp.Or(strings.TrimSpace(c.Label), c.Field)
	if !hasHan(raw) {
		if n, ok := names.translate(c.Field); ok {
			return chartName{n.Name, cmp.Or(c.Unit, n.Unit)}, true
		}
	}
	unit, known := "", true
	text := latinRun.ReplaceAllStringFunc(raw, func(run string) string {
		field := strings.Trim(run, "_")
		n, ok := names.translate(field)
		if !ok {
			known = false
			return run
		}
		unit = n.Unit
		return strings.Replace(run, field, n.Name, 1)
	})
	// 关联时加上的前缀常与字段含义重复，如「目标_月销售目标」。
	if prefix, rest, ok := strings.Cut(text, "_"); ok && prefix != "" && strings.Contains(rest, prefix) {
		text = rest
	}
	text = underscoreHan.ReplaceAllString(text, "$1$2")
	name, own := splitUnit(text)
	if m := moneyName.FindStringSubmatch(name); m != nil && own == "" && (c.Unit == "" || c.Unit == m[2]) {
		name, own = m[1], m[2]
	}
	// 由原字段计算出的同比、环比是百分比，不沿用原字段的单位。
	if chartRatio(name) {
		if unit != "%" {
			unit = ""
		}
		if strings.HasSuffix(raw, "_同比") || strings.HasSuffix(raw, "_环比") {
			unit = "%"
		}
	}
	return chartName{name, cmp.Or(c.Unit, own, unit)}, known
}

// named 返回以中文名称为标签的数据集合，不改动原数据；missing 收集没有中文名称的字段。
func (names chartNames) named(in conclusionDatasetInput) (conclusionDatasetInput, []string) {
	var missing []string
	in.Columns = slices.Clone(in.Columns)
	used := map[string]bool{}
	for i, c := range in.Columns {
		n, ok := names.of(c)
		if !ok && !hasHan(n.Name) {
			missing = append(missing, c.Field)
		}
		// 两个字段译成同名且单位相同时附上原字段名，避免无法区分。
		if used[n.Name+n.Unit] {
			n.Name += "（" + c.Field + "）"
		}
		used[n.Name+n.Unit] = true
		in.Columns[i].Label, in.Columns[i].Unit = n.Name, n.Unit
	}
	return in, missing
}

// chartNames 汇总图表所用数据表的字段名称。只有结果中出现英文字段时才查询来源注释；
// 注释读取失败不影响出图。同一字段名在不同数据表中含义不同时不采用。
func (s *Server) chartNames(rq *request, tables []string, units []topicUnitConclusion) chartNames {
	names, conflict := chartNames{}, map[string]bool{}
	add := func(n chartName, keys ...string) {
		for _, key := range keys {
			key = strings.ToLower(key)
			if key == "" || conflict[key] {
				continue
			}
			if old, ok := names[key]; ok && old != n {
				conflict[key] = true
				delete(names, key)
				continue
			}
			names[key] = n
		}
	}
	needed := func() bool {
		for _, unit := range units {
			if unit.material == nil {
				continue
			}
			for _, in := range unit.material.inputs {
				for _, c := range in.Columns {
					for _, run := range latinRun.FindAllString(cmp.Or(c.Label, c.Field), -1) {
						field := strings.Trim(run, "_")
						if _, ok := names[strings.ToLower(field)]; !ok && !in.intermediate && !chartAcronyms[strings.ToUpper(field)] {
							return true
						}
					}
				}
			}
		}
		return false
	}
	if rq == nil || rq.tenant == nil || !needed() {
		return names
	}
	// 沿数据集的来源展开，后代数据集通常沿用来源的字段名。
	seen := map[string]bool{}
	var bindings []registeredTable
	for queue := slices.Clone(tables); len(queue) > 0; queue = queue[1:] {
		id := queue[0]
		binding, found := s.resolveTable(rq.tenant, id)
		if seen[id] || !found {
			continue
		}
		seen[id] = true
		bindings = append(bindings, binding)
		if binding.Asset == nil {
			continue
		}
		queue = append(queue, binding.Asset.Parents...)
		columns := map[string]string{}
		for _, f := range binding.Table.Fields {
			columns[f.ID] = f.ColumnName
		}
		for _, f := range binding.Asset.Fields {
			if n, ok := commentName(f.Name); ok {
				n.Unit = cmp.Or(f.Unit, n.Unit)
				add(n, columns[f.ID])
			}
		}
	}
	if !needed() || s.store.db == nil {
		return names
	}
	ctx, cancel := context.WithTimeout(rq.r.Context(), commentBudget)
	defer cancel()
	for _, binding := range bindings {
		if binding.Asset != nil || binding.Registration == nil {
			continue
		}
		comments := s.fieldComments(ctx, rq, binding)
		for _, f := range binding.Table.Fields {
			if n, ok := commentName(comments[f.ColumnName]); ok {
				add(n, f.Alias, f.ColumnName)
			}
		}
	}
	return names
}

// fieldComments 返回一张来源表的字段注释，优先用缓存。调用时原事务可能已提交，因此另开只读事务取连接凭据。
func (s *Server) fieldComments(ctx context.Context, rq *request, binding registeredTable) map[string]string {
	key := rq.tenant.ID + "\x00" + binding.Table.ID + "\x00" + fingerprint(binding.Registration.Relation)
	if columns, ok := s.comments.get(key); ok {
		return columns
	}
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return nil
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	part := *rq
	part.tx, part.r = tx, rq.r.WithContext(ctx)
	comments, err := s.draftComments(&part, binding)
	ttl := commentTTL
	if err != nil {
		ttl = commentRetry
	}
	s.comments.put(key, comments.Columns, ttl)
	return comments.Columns
}

// chartAcronyms 是业务人员熟悉的缩写，不翻译。
var chartAcronyms = map[string]bool{"SKU": true, "SPU": true, "GMV": true, "ROI": true, "KPI": true, "VIP": true, "APP": true, "TOP": true, "B2B": true, "B2C": true, "O2O": true, "PV": true, "UV": true, "ARPU": true, "AI": true, "IT": true}

// chartPhrases 是需要整体翻译的字段名，键去掉分隔符并小写。
var chartPhrases = map[string]string{
	"instock": "是否有货", "storecode": "门店编码", "storename": "门店名称", "storeid": "门店编号", "samestoreflag": "同店标识", "samestore": "同店",
	"openedon": "开业日期", "createdat": "创建时间", "updatedat": "更新时间", "lastyear": "去年同期", "lastmonth": "上月", "yeartodate": "本年累计", "ytd": "本年累计", "mtd": "本月累计",
	"yoy": "同比", "mom": "环比", "unitprice": "单价", "grossprofit": "毛利", "netprofit": "净利润", "grossmargin": "毛利率", "actualamt": "实际值", "baseamt": "基期值",
	"periodkey": "期间", "periodmonth": "月份", "curdate": "日期", "avgprice": "均价", "productline": "产品线", "customercount": "客流人数", "ordercount": "订单数", "itemcount": "件数",
	"displayname": "名称", "username": "用户名", "businessunit": "业务单元", "completionrate": "完成率", "achievementrate": "达成率", "growthrate": "增长率", "conversionrate": "转化率",
}

// chartWords 是常用业务词汇，用于逐词翻译组合字段名。
var chartWords = map[string]string{
	"store": "门店", "shop": "门店", "outlet": "网点", "brand": "品牌", "product": "产品", "goods": "商品", "item": "商品", "category": "品类", "series": "系列", "model": "型号",
	"region": "区域", "area": "面积", "district": "地区", "province": "省份", "city": "城市", "country": "国家", "market": "市场", "channel": "渠道", "industry": "产业", "domain": "领域",
	"customer": "客户", "client": "客户", "member": "会员", "user": "用户", "vendor": "供应商", "supplier": "供应商", "employee": "员工", "staff": "员工", "department": "部门", "dept": "部门", "org": "组织", "company": "公司", "entity": "主体", "warehouse": "仓库", "project": "项目", "contract": "合同",
	"sales": "销售", "sale": "销售", "order": "订单", "purchase": "采购", "stock": "库存", "inventory": "库存", "delivery": "交付", "return": "退货", "refund": "退款", "expense": "费用", "fee": "费用", "discount": "折扣", "tax": "税额",
	"revenue": "收入", "income": "收入", "cost": "成本", "profit": "利润", "margin": "毛利", "price": "单价", "amount": "金额", "amt": "金额", "qty": "数量", "quantity": "数量", "units": "销量", "count": "数量", "cnt": "数量", "num": "数量", "number": "数量", "volume": "量", "value": "值", "balance": "余额",
	"actual": "实际", "target": "目标", "budget": "预算", "plan": "计划", "forecast": "预测", "base": "基期", "current": "本期", "previous": "上期", "prev": "上期", "last": "上期",
	"rate": "率", "ratio": "比率", "percent": "占比", "pct": "占比", "share": "占比", "completion": "完成", "achievement": "达成", "growth": "增长", "conversion": "转化",
	"total": "合计", "sum": "合计", "avg": "平均", "average": "平均", "max": "最高", "min": "最低", "gross": "毛", "net": "净", "diff": "差额", "gap": "差距",
	"period": "期间", "date": "日期", "time": "时间", "day": "日", "week": "周", "month": "月份", "quarter": "季度", "year": "年份",
	"name": "名称", "code": "编码", "id": "编号", "no": "编号", "type": "类型", "kind": "类型", "status": "状态", "level": "等级", "rank": "排名", "flag": "标识", "scenario": "场景", "currency": "币种", "description": "说明", "account": "科目", "version": "版本", "generation": "代次", "weight": "重量", "color": "颜色",
}

// glossaryName 按业务词汇翻译英文字段名。每个词都能翻译才采用，避免中英混杂或误译。
func glossaryName(field string) (string, bool) {
	var out strings.Builder
	for _, word := range fieldWords(field) {
		if zh := cmp.Or(chartPhrases[word], chartWords[word]); zh != "" {
			out.WriteString(zh)
			continue
		}
		parts := segmentWord(word)
		if parts == nil {
			return "", false
		}
		for _, part := range parts {
			out.WriteString(cmp.Or(chartPhrases[part], chartWords[part]))
		}
	}
	return out.String(), out.Len() > 0
}

// fieldWords 把字段名拆成小写单词，整体或相邻单词是固定说法时合并。
func fieldWords(field string) []string {
	var words []string
	var word []rune
	flush := func() {
		if len(word) > 0 {
			words, word = append(words, strings.ToLower(string(word))), nil
		}
	}
	runes := []rune(field)
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if i > 0 && unicode.IsUpper(r) && unicode.IsLower(runes[i-1]) {
			flush()
		}
		word = append(word, r)
	}
	flush()
	var out []string
	for i := 0; i < len(words); {
		n := len(words) - i
		for ; n > 1; n-- {
			if joined := strings.Join(words[i:i+n], ""); chartPhrases[joined] != "" {
				out = append(out, joined)
				break
			}
		}
		if n <= 1 {
			n = 1
			out = append(out, words[i])
		}
		i += n
	}
	return out
}

// segmentWord 把连写的单词（如 SALESTARGET）拆成词汇中的最少词数，不能完整拆分时返回空。
func segmentWord(word string) []string {
	best := make([][]string, len(word)+1)
	best[0] = []string{}
	for end := 1; end <= len(word); end++ {
		for start := range end {
			part := word[start:end]
			// 两个字母的词过短，连写时容易误拆。
			if best[start] == nil || len(part) < 3 || chartPhrases[part] == "" && chartWords[part] == "" {
				continue
			}
			if best[end] == nil || len(best[start])+1 < len(best[end]) {
				best[end] = append(slices.Clone(best[start]), part)
			}
		}
	}
	if len(best[len(word)]) == 0 {
		return nil
	}
	return best[len(word)]
}
