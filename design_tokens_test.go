package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	s "github.com/egoist/mygo/style"
)

var rawColorRE = regexp.MustCompile(`#[0-9A-Fa-f]{6}\b`)

// 颜色只能来自 design_tokens.go 的语义 token，避免再次出现蓝色选中系统、
// 散落的琥珀色或各家 agent 的硬编码色值。
func TestNoRawColors(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "build", "node_modules", ".mygo":
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "design_tokens.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if m := rawColorRE.FindString(line); m != "" {
				rel, _ := filepath.Rel(root, path)
				offenders = append(offenders, fmt.Sprintf("%s:%d %s", rel, i+1, m))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(offenders) > 0 {
		t.Fatalf("发现 design_tokens.go 之外的颜色字面量，请改用语义 token：\n%s", strings.Join(offenders, "\n"))
	}
}

// 状态语义不可再漂移：进行中=薄荷，完成=绿，等待=蜂蜜，失败=红。
func TestStateColorSemantics(t *testing.T) {
	cases := []struct{ state, want string }{
		{"working", tkAccent},
		{"done", tkSuccess},
		{"blocked", tkWarn},
		{"error", tkDanger},
	}
	for _, tc := range cases {
		if got, want := stateColor(tc.state), s.Hex(tc.want); got != want {
			t.Errorf("stateColor(%q) = %v，期望 %v", tc.state, got, want)
		}
	}
	if _, _, got := agentStateMeta("working", "", nil); got != s.Hex(tkAccent) {
		t.Errorf("agentStateMeta working 应使用品牌薄荷，得到 %v", got)
	}
	if _, _, got := agentStateMeta("done", "", nil); got != s.Hex(tkSuccess) {
		t.Errorf("agentStateMeta done 应使用完成绿，得到 %v", got)
	}
	if _, _, got := agentStateMeta("blocked", "permission", nil); got != s.Hex(tkWarn) {
		t.Errorf("agentStateMeta blocked 应使用品牌蜂蜜，得到 %v", got)
	}
}
