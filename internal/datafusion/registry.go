package datafusion

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
)

//go:embed operators.yaml
var manifest []byte

// Method 是编排服务允许解析的链式调用。示例只用于展示，不作为执行代码。
type Method struct {
	Method, Name, Description, Parameters, Application, Stage, Signature string
}

// Node 固定执行图节点的参数个数、版本与编译阶段。
type Node struct {
	Version, Arity int
	Stage          string
}

// registry 同时服务交互式编排、已封存图校验和声明式加工编译。
type registry struct {
	Version                     int
	Engine                      string
	Nodes                       map[string]Node
	Processing, Queries, Shared []string
	Methods                     []Method
	relation                    []string
}

var namePattern = regexp.MustCompile("^[a-z][a-zA-Z0-9_]*$")
var signaturePattern = regexp.MustCompile("^(?:[snboi]*[+*]?)(?:[|][snboi]+[+*]?)*$")

// parseRegistry 严格解析单份清单。禁止重复定义、未知后端及无效图节点，避免启动部分可用的目录。
func parseRegistry(raw []byte) (registry, error) {
	var cfg registry
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil {
		return cfg, err
	}
	if dec.Decode(new(any)) != io.EOF || cfg.Version != 1 || cfg.Engine != "datafusion" || len(cfg.Nodes) == 0 || len(cfg.Methods) == 0 {
		return cfg, errors.New("算子清单缺失、版本或引擎不正确")
	}
	for k, n := range cfg.Nodes {
		if !namePattern.MatchString(k) || n.Version != 1 || !slices.Contains([]string{"batch", "read", "formula", "result", "aggregate", "detail"}, n.Stage) || n.Arity < -1 || n.Arity > 2 {
			return cfg, fmt.Errorf("图节点 %q 无效", k)
		}
	}
	known := map[string]bool{}
	for _, m := range cfg.Methods {
		if !namePattern.MatchString(m.Method) || known[m.Method] || m.Name == "" || m.Description == "" || m.Parameters == "" || m.Application == "" || !signaturePattern.MatchString(m.Signature) || !slices.Contains([]string{"source", "input", "aggregate", "formula", "scale", "result", "relation"}, m.Stage) {
			return cfg, fmt.Errorf("算子契约 %q 重复或无效", m.Method)
		}
		known[m.Method] = true
		if m.Stage == "relation" {
			cfg.relation = append(cfg.relation, m.Method)
		}
	}
	for _, list := range [][]string{cfg.Shared, cfg.Processing, cfg.Queries} {
		if len(list) == 0 {
			return cfg, errors.New("编排入口不能为空")
		}
		for i, k := range list {
			if !namePattern.MatchString(k) || slices.Contains(list[:i], k) {
				return cfg, fmt.Errorf("算子 %q 重复或无效", k)
			}
		}
	}
	for _, k := range cfg.Shared {
		if !known[k] || slices.Contains(cfg.relation, k) {
			return cfg, fmt.Errorf("共用算子 %q 无效", k)
		}
		cfg.relation = append(cfg.relation, k)
	}
	return cfg, nil
}

// mustLoad 在应用接收请求前注册所有算子。配置有误时立即阻止启动。
func mustLoad() registry {
	r, err := parseRegistry(manifest)
	if err != nil {
		panic(err)
	}
	return r
}

var registered = mustLoad()

// Engine 返回所有内置算子登记的计算后端。
func Engine() string { return registered.Engine }

// Methods 返回按编排显示次序排列的调用契约副本。
func Methods() []Method { return slices.Clone(registered.Methods) }

// Nodes 返回图节点白名单，供构图和复核使用。
func Nodes() map[string]Node { return maps.Clone(registered.Nodes) }

// Relations 返回已登记的明细步骤，包括与指标共用的方法。
func Relations() []string { return slices.Clone(registered.relation) }

// HasRelation 在静态校验和编译之前拒绝未登记的明细算子。
func HasRelation(op string) bool { return slices.Contains(registered.relation, op) }

// HasProcess 阻止编排使用未在清单中开放的加工步骤。
func HasProcess(op string) bool { return slices.Contains(registered.Processing, op) }

// HasQuery 验证数据集查询入口。
func HasQuery(op string) bool { return slices.Contains(registered.Queries, op) }
