package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestArchiveMergedWorkspace(t *testing.T) {
	var p ArchivePreview
	var deletes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deletes = append(deletes, r.URL.RawQuery)
			_ = json.NewEncoder(w).Encode(ArchiveResult{DeletedBranch: p.Branch})
			return
		}
		if r.URL.Query().Get("fetch") != "1" {
			t.Error("判断有没有合并前应先获取远端")
		}
		_ = json.NewEncoder(w).Encode(p)
	}))
	defer srv.Close()
	c := New(srv.URL)
	for name, bad := range map[string]ArchivePreview{
		"没合并":    {Branch: "feat/x", Head: "abc", BaseBranch: "main", Unmerged: 2},
		"没有分支":   {KeptBranch: "other"},
		"有游离提交":  {Branch: "feat/x", Head: "abc", MergedInto: "main", Orphans: 1},
		"是别人的基准": {BaseOf: "b"},
		"有没提交的":  {Branch: "feat/x", Head: "abc", MergedInto: "main", Dirty: []string{"a"}},
	} {
		p = bad
		if _, err := c.ArchiveMergedWorkspace("w1"); err == nil || len(deletes) != 0 {
			t.Fatalf("%s时不该归档: %v %v", name, err, deletes)
		}
	}
	p = ArchivePreview{Branch: "feat/x", Head: "abc", BaseBranch: "main", MergedInto: "origin/main"}
	if res, err := c.ArchiveMergedWorkspace("w1"); err != nil || res.DeletedBranch != "feat/x" || len(deletes) != 1 || deletes[0] != "delete_branch=abc" {
		t.Fatalf("合并了应连分支一起删: %+v %v %v", res, err, deletes)
	}
}
