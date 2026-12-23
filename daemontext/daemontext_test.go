package daemontext

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// daemon 那边会发给界面的代码：这些包里的中文都可能出现在界面上。
var daemonPackages = []string{"engine", "engine/pty", "server", "remote", "client"}

// 不会显示在界面上的中文：日志、命令行输出、命令行参数说明、写进 git 的内容等。按所在的调用判断。
var notShownCalls = map[string]bool{
	"bilingual":  true, // 两种语言写在一起
	"log.Printf": true, "log.Println": true, "fmt.Printf": true, "fmt.Println": true, "fmt.Fprintf": true,
	"fs.String": true, "fs.Bool": true, "fs.Int": true, "flag.String": true, "flag.Bool": true,
	"o.git":            true, // 提交说明
	"collect":          true, // diff 统计的内部标签，没有显示
	"strings.Contains": true, // 判断用，不显示
}

// 按内容判断的几处：演示仓库的种子文件、写进终端的脚本和发给 Agent 的说明（这些按界面语言生成，见 engine/language.go）。
func notShownText(s string) bool {
	for _, p := range []string{"# hivetty-demo", "package main", "[%s 已退出", "[hivetty 评审回传]", "[SSH ",
		"[没有建成独立分支", "[远端没有", "[要登录才能重连", "[没有找到之前的远端任务"} {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return s == "（旧版本）"
}

type daemonString struct {
	pos  string
	call string
	text string
}

func calleeName(e ast.Expr) string {
	switch f := e.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name + "." + f.Sel.Name
		}
		return "." + f.Sel.Name
	}
	return ""
}

// daemonStrings 找出 daemon 代码里所有带汉字的字符串（注释不算），连同它所在的调用。
func daemonStrings(t *testing.T) []daemonString {
	t.Helper()
	var out []daemonString
	fset := token.NewFileSet()
	for _, pkg := range daemonPackages {
		files, err := filepath.Glob(filepath.Join("..", filepath.FromSlash(pkg), "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("找不到 %s 的源码: %v", pkg, err)
		}
		for _, fn := range files {
			if strings.HasSuffix(fn, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, fn, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			var stack []ast.Node
			ast.Inspect(f, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				lit, ok := n.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					return true
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil || !HasHan(s) {
					return true
				}
				call := ""
				for i := len(stack) - 2; i >= 0; i-- {
					if c, ok := stack[i].(*ast.CallExpr); ok {
						call = calleeName(c.Fun)
						break
					}
				}
				out = append(out, daemonString{pos: fset.Position(lit.Pos()).String(), call: call, text: s})
				return true
			})
		}
	}
	return out
}

// covered：表里有这句话；或者它是拼接出来的一段（"运行中: " + cmd），表里有补上 %s 的格式串。
func covered(s string) bool {
	for _, k := range []string{s, s + "%s", "%s" + s, strings.TrimSpace(s) + " %s"} {
		if _, ok := English[k]; ok {
			return true
		}
	}
	return false
}

func TestEveryDaemonTextHasEnglish(t *testing.T) {
	strs := daemonStrings(t)
	if len(strs) < 100 {
		t.Fatalf("只找到 %d 句中文，扫描的范围不对", len(strs))
	}
	for _, s := range strs {
		if notShownCalls[s.call] || notShownText(s.text) {
			continue
		}
		if !covered(s.text) {
			t.Errorf("%s: %q 没有英文（在 daemontext/english.go 里补上）", s.pos, s.text)
		}
	}
}

func TestEnglishTableIsWellFormed(t *testing.T) {
	for zh, en := range English {
		if HasHan(en) {
			t.Errorf("%q 的译文里还有中文: %q", zh, en)
		}
		if strings.TrimSpace(en) == "" {
			t.Errorf("%q 的译文是空的", zh)
		}
		if zv, ev := Verbs(zh), Verbs(en); !slices.Equal(zv, ev) {
			t.Errorf("%q 和译文 %q 的格式动词不一致: %v vs %v", zh, en, zv, ev)
		}
	}
}

func TestToEnglish(t *testing.T) {
	for in, want := range map[string]string{
		"等待输入":                                     "waiting for input",
		"运行中: npm test":                            "running: npm test",
		"疑似等待权限确认":                                 "probably waiting for a permission decision",
		"重命名为 fix-login":                           "renamed to fix-login",
		"执行中 (42%)":                                "working (42%)",
		"命令已结束 (code=2, 3.5s)":                     "command ended (code=2, 3.5s)",
		"等待权限确认: Bash":                             "waiting for permission: Bash",
		"未知 agent \"foo\"":                         "Unknown agent \"foo\"",
		"终端 w1/t2 已退出":                             "Terminal w1/t2 has exited",
		"重启主终端: 启动终端: pty: argv 为空":                "Restarting the main terminal: Starting the terminal: pty: argv is empty",
		"工作区不存在: 未知仓库":                             "Workspace not found: unknown repository",
		"git push 失败: rejected (non-fast-forward)": "git push failed: rejected (non-fast-forward)",
		"engine: 主仓库有未提交改动，无法合并（先提交或 stash）:\nM a.go\nM b.go": "engine: the main repository has uncommitted changes, so it can't merge (commit or stash first):\nM a.go\nM b.go",
		"HTTP 500: 工作区名称不能为空":                                 "HTTP 500: The workspace name can't be empty",
		"需要写权限":                                               "需要写权限", // Agent 自己报的说明，不在表里，原样显示
		"/Users/me/项目":                                        "/Users/me/项目",
		"plain english":                                       "plain english",
		"":                                                    "",
	} {
		if got := ToEnglish(in); got != want {
			t.Errorf("ToEnglish(%q) = %q, want %q", in, got, want)
		}
		if got := ToEnglish(in); got != want { // 第二次走缓存
			t.Errorf("缓存后 ToEnglish(%q) = %q, want %q", in, got, want)
		}
	}
}

// 手机控制台那份表要和这里一致。
func TestPhoneScriptIsUpToDate(t *testing.T) {
	got, err := os.ReadFile(filepath.Join("..", filepath.FromSlash(PhoneScriptPath)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, PhoneScript()) {
		t.Fatalf("%s 过期了，运行 go generate ./daemontext", PhoneScriptPath)
	}
}
