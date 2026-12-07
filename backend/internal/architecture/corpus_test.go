package architecture

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// backendRoot 是 go.mod 所在目录，也是基线与报告的位置。测试的工作目录是
// backend/internal/architecture，因此 "../.." 即 backend。
const backendRoot = "../.."

// scanRoot 是实际被扫描的源码根。
//
// 默认等于 backendRoot（扫工作区）。设置 ARCH_ROOT 后可指向任意快照，
// 用于回答"已提交状态是否通过门禁"——工作区常有并发改动，直接扫工作区
// 会让基线抓到别人的在途修改。
func scanRoot() string {
	if v := os.Getenv("ARCH_ROOT"); v != "" {
		return v
	}
	return backendRoot
}

// snapshotMode 表示本次扫描的是外部快照而非工作区。
func snapshotMode() bool { return os.Getenv("ARCH_ROOT") != "" }

// scanPackages 是被架构断言约束的包集合，与
// docs/plan/supervision-architecture-convergence-plan-20261206.md 附录 B 的
// 登记范围一致。新增包必须同时在该文档登记，否则断言覆盖不到。
var scanPackages = []string{
	"internal/supervision",
	"internal/subagentbatch",
	"internal/team",
	"internal/agentcontrol",
	"internal/agent",
	"internal/agentresult",
	"internal/agentstatus",
	"internal/events",
}

// violation 是一条被断言检出的债务/违规。
type violation struct {
	Rule   string `json:"rule"`
	File   string `json:"file"` // 相对 backend/，使用 / 分隔
	Line   int    `json:"line"`
	Detail string `json:"detail"`
	// Hard 表示该项无视基线与策略、必须立即为 0（用于"无论如何都不能出现"的方向性错误）。
	Hard bool `json:"hard,omitempty"`
}

type sourceFile struct {
	rel    string // "internal/supervision/types.go"
	dir    string // "internal/supervision"
	ast    *ast.File
	isTest bool
}

type corpus struct {
	fset    *token.FileSet
	files   []*sourceFile
	byDir   map[string][]*sourceFile
	missing []string
}

func loadCorpus(t *testing.T) *corpus {
	t.Helper()
	c := &corpus{fset: token.NewFileSet(), byDir: map[string][]*sourceFile{}}
	for _, dir := range scanPackages {
		abs := filepath.Join(scanRoot(), filepath.FromSlash(dir))
		entries, err := os.ReadDir(abs)
		if err != nil {
			// 包在后续 Phase 被删除是合法结果；记录后跳过，不静默通过。
			c.missing = append(c.missing, dir)
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			rel := dir + "/" + e.Name()
			f, err := parser.ParseFile(c.fset, filepath.Join(abs, e.Name()), nil, 0)
			if err != nil {
				t.Fatalf("parse %s: %v", rel, err)
			}
			sf := &sourceFile{
				rel:    rel,
				dir:    dir,
				ast:    f,
				isTest: strings.HasSuffix(e.Name(), "_test.go"),
			}
			c.files = append(c.files, sf)
			c.byDir[dir] = append(c.byDir[dir], sf)
		}
	}
	sort.Slice(c.files, func(i, j int) bool { return c.files[i].rel < c.files[j].rel })
	return c
}

func (c *corpus) pos(n ast.Node) token.Position { return c.fset.Position(n.Pos()) }

func (c *corpus) violationAt(rule string, f *sourceFile, n ast.Node, detail string) violation {
	return violation{Rule: rule, File: f.rel, Line: c.pos(n).Line, Detail: detail}
}

// prodFiles 返回非测试文件；prodDirs 限定到给定目录。
func (c *corpus) prodFiles(dirs ...string) []*sourceFile {
	want := map[string]bool{}
	for _, d := range dirs {
		want[d] = true
	}
	var out []*sourceFile
	for _, f := range c.files {
		if f.isTest {
			continue
		}
		if len(want) > 0 && !want[f.dir] {
			continue
		}
		out = append(out, f)
	}
	return out
}

func sortViolations(vs []violation) {
	sort.Slice(vs, func(i, j int) bool {
		if vs[i].File != vs[j].File {
			return vs[i].File < vs[j].File
		}
		if vs[i].Line != vs[j].Line {
			return vs[i].Line < vs[j].Line
		}
		return vs[i].Detail < vs[j].Detail
	})
}

// builtinTypes 用于区分"命名状态类型"和 `string` 这类内建类型。
// 命名类型才参与 A1 的门禁；内建类型只登记（它们本身就是"状态没有类型"的债务）。
var builtinTypes = map[string]bool{
	"bool": true, "string": true, "byte": true, "rune": true, "error": true, "any": true,
	"int": true, "int8": true, "int16": true, "int32": true, "int64": true,
	"uint": true, "uint8": true, "uint16": true, "uint32": true, "uint64": true,
	"uintptr": true, "float32": true, "float64": true, "complex64": true, "complex128": true,
}

// typeNameOf 解出类型表达式的名字，并报告它是否是命名类型。
func typeNameOf(expr ast.Expr) (name string, named bool) {
	switch t := expr.(type) {
	case nil:
		return "", false
	case *ast.StarExpr:
		return typeNameOf(t.X)
	case *ast.ParenExpr:
		return typeNameOf(t.X)
	case *ast.Ellipsis:
		return typeNameOf(t.Elt)
	case *ast.Ident:
		return t.Name, !builtinTypes[t.Name]
	case *ast.SelectorExpr:
		return t.Sel.Name, true
	case *ast.IndexExpr:
		return typeNameOf(t.X)
	case *ast.IndexListExpr:
		return typeNameOf(t.X)
	case *ast.ArrayType:
		n, _ := typeNameOf(t.Elt)
		return "[]" + n, false
	case *ast.InterfaceType:
		return "interface{}", false
	case *ast.FuncType:
		return "func", false
	case *ast.MapType:
		return "map", false
	case *ast.ChanType:
		return "chan", false
	default:
		return "", false
	}
}

// funcSubjectType 返回一个 bool 谓词的"主语类型"：方法的接收者类型，或第一个参数的类型。
func funcSubjectType(fn *ast.FuncDecl) (name string, named bool) {
	if fn.Recv != nil && len(fn.Recv.List) > 0 {
		return typeNameOf(fn.Recv.List[0].Type)
	}
	if fn.Type.Params == nil || len(fn.Type.Params.List) == 0 {
		return "", false
	}
	field := fn.Type.Params.List[0]
	// `a, b Status` 与 `s Status` 等价，取类型即可。
	return typeNameOf(field.Type)
}

// returnsSingleBool 判断函数是否恰好返回一个 bool。
func returnsSingleBool(fn *ast.FuncDecl) bool {
	if fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
		return false
	}
	field := fn.Type.Results.List[0]
	if len(field.Names) > 1 {
		return false
	}
	id, ok := field.Type.(*ast.Ident)
	return ok && id.Name == "bool"
}

// walkFuncs 遍历文件内所有函数声明（含方法）。
func walkFuncs(f *sourceFile, fn func(*ast.FuncDecl)) {
	for _, d := range f.ast.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			fn(fd)
		}
	}
}

// walkAll 对文件做一次完整 AST 遍历。
func walkAll(f *sourceFile, fn func(ast.Node) bool) {
	ast.Inspect(f.ast, fn)
}

// unquoteStringLit 解出字符串字面量的值。
func unquoteStringLit(n ast.Node) (string, bool) {
	lit, ok := n.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	if s, err := strconv.Unquote(lit.Value); err == nil {
		return s, true
	}
	// 非法转义时退化为去引号，保证断言不会因为一行坏字面量而崩掉。
	s := lit.Value
	if len(s) >= 2 {
		s = s[1 : len(s)-1]
	}
	return s, true
}

// enclosingFuncRanges 返回名字匹配 re 的函数的源码区间，用于 allowlist。
func enclosingFuncRanges(c *corpus, files []*sourceFile, match func(string) bool) [][2]token.Pos {
	var out [][2]token.Pos
	for _, f := range files {
		walkFuncs(f, func(fn *ast.FuncDecl) {
			if fn.Body != nil && match(fn.Name.Name) {
				out = append(out, [2]token.Pos{fn.Body.Pos(), fn.Body.End()})
			}
		})
	}
	return out
}

func inRanges(pos token.Pos, ranges [][2]token.Pos) bool {
	for _, r := range ranges {
		if pos >= r[0] && pos < r[1] {
			return true
		}
	}
	return false
}
