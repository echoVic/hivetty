package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/echoVic/hivetty/client"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestWorkspaceTabContextMenuAndKeyboard(t *testing.T) {
	useEnglish(t)
	a := newTestWorkbench()
	a.workspaces[1].Name = "Login workspace"
	tt := ui.NewTester(a.view, 1100, 700)
	tt.SetSystemMenus(true)

	choose := func(path ...string) {
		t.Helper()
		if err := tt.RightClick("Login workspace"); err != nil {
			t.Fatal(err)
		}
		if err := tt.ChooseMenuItem(path...); err != nil {
			t.Fatal(err)
		}
	}
	choose("Tab color", "Blue")
	if _, ok := tt.Find("Tab color: Blue"); !ok {
		t.Fatal("workspace color indicator missing")
	}
	choose("Pin workspace")
	if _, ok := tt.Find("Pinned workspace"); !ok {
		t.Fatal("workspace pin indicator missing")
	}
	if a.selID != "s-1" {
		t.Fatalf("pinning another workspace changed selection to %q", a.selID)
	}

	tt.Key(ui.Cmd, ui.Key1)
	if a.selID != "s-2" {
		t.Fatalf("Cmd+1 selected %q, want pinned s-2", a.selID)
	}
	if err := tt.Click("Login workspace"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyDown)
	if a.selID != "s-1" {
		t.Fatalf("Down selected %q, want s-1 after the pinned row", a.selID)
	}
	tt.Key(ui.Shift, ui.KeyF10)
	if !slices.Contains(tt.Menu(), "Pin workspace") {
		t.Fatalf("Shift+F10 did not open the focused workspace's context menu: %v", tt.Menu())
	}
	tt.CloseMenu()

	choose("Tab color", "Clear color")
	if _, ok := tt.Find("Tab color: Blue"); ok {
		t.Fatal("cleared workspace color indicator remains visible")
	}
	choose("Unpin workspace")
	if _, ok := tt.Find("Pinned workspace"); ok {
		t.Fatal("unpinned workspace indicator remains visible")
	}
}

func TestWorkspaceTabLayoutRoundTrip(t *testing.T) {
	a := newTestWorkbench()
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	a.setWorkspaceTabColor("s-1", "blue")
	a.toggleWorkspacePinned("s-2")
	a.setWorkspaceTabColor("s-2", "red")

	b := &app{layoutPath: a.layoutPath}
	b.loadLayoutState()
	// A daemon cold restore returns the same IDs in daemon order.
	b.reconcileLoadedLayout([]client.Workspace{*a.findWorkspace("s-1"), *a.findWorkspace("s-2")})
	if b.selID != "s-1" || !slices.Equal(workspaceIDs(b.workspaces), []string{"s-2", "s-1"}) {
		t.Fatalf("restored selection and order = %q, %v", b.selID, workspaceIDs(b.workspaces))
	}
	if b.workspaceTabs["s-1"] != (workspaceTabState{Color: "blue"}) ||
		b.workspaceTabs["s-2"] != (workspaceTabState{Color: "red", Pinned: true}) {
		t.Fatalf("restored workspace tab metadata = %+v", b.workspaceTabs)
	}
	b.setWorkspaceTabColor("s-2", "")
	b.toggleWorkspacePinned("s-2")
	b.removeWorkspaceLocal("s-1")
	c := &app{layoutPath: a.layoutPath}
	c.loadLayoutState()
	if len(c.workspaceTabs) != 0 {
		t.Fatalf("cleared or closed workspace tab metadata persisted: %+v", c.workspaceTabs)
	}
}

func TestWorkspaceTabLegacyLayout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "layout.json")
	if err := os.WriteFile(path, []byte(`{"version":4,"selected_wid":"s-1","workspace_order":["s-2","s-1"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &app{layoutPath: path}
	a.loadLayoutState()
	a.reconcileLoadedLayout([]client.Workspace{{ID: "s-1"}, {ID: "s-2"}})
	if a.selID != "s-1" || len(a.workspaceTabs) != 0 || !slices.Equal(workspaceIDs(a.workspaces), []string{"s-2", "s-1"}) {
		t.Fatalf("legacy layout restored as selection %q, tabs %+v, order %v", a.selID, a.workspaceTabs, workspaceIDs(a.workspaces))
	}
}

func TestWorkspaceTabPinOrderAndDragBoundaries(t *testing.T) {
	a := newTestWorkbench()
	a.upsertWorkspace(client.Workspace{ID: "s-3"})
	a.upsertWorkspace(client.Workspace{ID: "s-4"})
	a.setWorkspaceTabColor("s-3", "blue")
	a.reorderWorkspaceTabs([]int{3}, 2)
	a.toggleWorkspacePinned("s-3")
	a.toggleWorkspacePinned("s-2")
	check := func(want ...string) {
		t.Helper()
		if got := workspaceIDs(a.workspaces); !slices.Equal(got, want) || !slices.Equal(a.workspaceOrder, want) {
			t.Fatalf("workspace IDs = %v, saved order = %v, want %v", got, a.workspaceOrder, want)
		}
	}
	check("s-3", "s-2", "s-1", "s-4")
	a.reorderWorkspaceTabs([]int{0}, 4) // Pinned across the boundary: last pinned.
	check("s-2", "s-3", "s-1", "s-4")
	a.reorderWorkspaceTabs([]int{3}, 0) // Unpinned across the boundary: first unpinned.
	check("s-2", "s-3", "s-4", "s-1")
	a.reorderWorkspaceTabs([]int{1}, 0) // A move within the pinned group.
	check("s-3", "s-2", "s-4", "s-1")
	a.reorderWorkspaceTabs([]int{0, 2}, 4) // Mixed groups have no shared drop boundary.
	check("s-3", "s-2", "s-4", "s-1")
	a.setWorkspaceList([]client.Workspace{{ID: "s-1"}, {ID: "s-2"}, {ID: "s-3"}, {ID: "s-4"}, {ID: "s-5"}})
	check("s-3", "s-2", "s-4", "s-1", "s-5")
	a.toggleWorkspacePinned("s-3")
	check("s-2", "s-3", "s-4", "s-1", "s-5")
	if a.selID != "s-1" || a.workspaceTabs["s-3"] != (workspaceTabState{Color: "blue"}) {
		t.Fatalf("selection and s-3 metadata after unpinning = %q, %+v", a.selID, a.workspaceTabs["s-3"])
	}
}

func TestWorkspaceTabPinAppearsAboveCollapsedRepo(t *testing.T) {
	a := newTestWorkbench()
	a.workspaces[0].Name, a.workspaces[1].Name = "Local shell", "Login agent"
	a.workspaces[0].RepoRoot, a.workspaces[1].RepoRoot = "/repo/project", "/repo/project"
	a.toggleWorkspacePinned("s-2")
	a.toggleSidebarGrouped()
	a.toggleRepoCollapsed("/repo/project")
	tt := ui.NewTester(a.view, 1100, 700)
	pinned, pinnedOK := tt.Find("Login agent")
	header, headerOK := tt.Find("project")
	if !pinnedOK || !headerOK || pinned.Y >= header.Y || tt.HasText("Local shell") {
		t.Fatalf("grouped sidebar did not show the pinned tab above the collapsed repo: %v", tt.Texts())
	}
}

func TestWorkspaceTabPointerDragAcrossPinBoundary(t *testing.T) {
	a := newTestWorkbench()
	a.upsertWorkspace(client.Workspace{ID: "s-3", Name: "Workspace three"})
	a.upsertWorkspace(client.Workspace{ID: "s-4", Name: "Workspace four"})
	a.toggleWorkspacePinned("s-1")
	a.toggleWorkspacePinned("s-2")
	tt := ui.NewTester(a.view, 1100, 700)
	drag := func(from, to string) {
		t.Helper()
		start, startOK := tt.Find(from)
		end, endOK := tt.Find(to)
		if !startOK || !endOK {
			t.Fatalf("could not find drag rows %q and %q", from, to)
		}
		startPoint, endPoint := start.Center(), end.Center()
		// Use the card padding to keep the press outside the editable title.
		startPoint.X, endPoint.X = 13, 13
		tt.Drag(startPoint, endPoint)
	}
	drag("demo-repo", "Workspace four")
	drag("Workspace four", "修复登录超时")
	// MyGo selects the dragged row on press; the drop keeps that row selected.
	if got := workspaceIDs(a.workspaces); !slices.Equal(got, []string{"s-2", "s-1", "s-4", "s-3"}) || a.selID != "s-4" {
		t.Fatalf("drag left order %v and selection %q", got, a.selID)
	}
}

func TestWorkspaceTabIndicatorContrast(t *testing.T) {
	for _, pal := range []themePalette{lightPalette, darkPalette} {
		for _, value := range []string{pal.SidebarBg, pal.SurfaceSel, pal.SurfaceHov, pal.HoneyBg} {
			bg := style.Hex(value)
			for _, color := range workspaceTabColors {
				fg := workspaceTabIndicatorColor(style.Hex(pal.ANSI[color.ansi]), bg)
				if contrastRatio(fg, bg) < 3 {
					t.Errorf("%s marker lacks contrast on %s", color.id, value)
				}
			}
		}
	}
}

func TestWorkspaceTabSessionRecoveryRemapsIDs(t *testing.T) {
	a := newTestWorkbench()
	a.layoutPath = filepath.Join(t.TempDir(), "layout.json")
	// Multiple local workspaces may start in the same directory.
	dir := t.TempDir()
	a.workspaces[0].Dir = dir
	a.workspaces[1].Kind, a.workspaces[1].Dir, a.workspaces[1].Agent = "local", dir, "shell"
	a.toggleWorkspacePinned("s-2")
	a.setWorkspaceTabColor("s-1", "blue")
	a.setWorkspaceTabColor("s-2", "gold")
	a.selID = "s-1"
	a.saveLayoutIfChanged()

	var created []client.Workspace
	var recoveryReads int
	partialList := make(chan []client.Workspace, 1)
	finishList := make(chan struct{})
	transport := workspaceTabTestTransport(func(r *http.Request) *http.Response {
		w := httptest.NewRecorder()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/state/restore":
			_ = json.NewEncoder(w).Encode(map[string]any{"workspaces": []client.Workspace{}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workspaces":
			var req client.CreateWorkspaceRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			ws := client.Workspace{ID: fmt.Sprintf("new-%d", len(created)+1), Name: req.Name, Dir: req.Dir, Kind: req.Kind}
			created = append(created, ws)
			_ = json.NewEncoder(w).Encode(ws)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/workspaces/new-2/terminals":
			_ = json.NewEncoder(w).Encode(client.WorkspaceTerminal{ID: "new-terminal"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/workspaces":
			recoveryReads++
			if recoveryReads == 1 {
				_ = json.NewEncoder(w).Encode([]client.Workspace{})
			} else {
				// Polling can see a workspace before the restore action finishes.
				partialList <- slices.Clone(created[:1])
				<-finishList
				_ = json.NewEncoder(w).Encode(created)
			}
		default:
			t.Errorf("unexpected restore request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result()
	})
	b := &app{layoutPath: a.layoutPath, cli: client.New("http://hivetty.test"), connOK: true}
	b.cli.HTTP.Transport = transport
	b.loadLayoutState()
	b.reconcileLoadedLayout(nil)
	b.saveLayoutIfChanged()
	b.restoreSavedSessionAction()
	select {
	case workspaces := <-partialList:
		b.setWorkspaceList(workspaces)
		b.saveLayoutIfChanged()
		close(finishList)
	case <-time.After(3 * time.Second):
		close(finishList)
		t.Fatal("restore did not reach the last list request")
	}
	deadline := time.Now().Add(3 * time.Second)
	for b.restoringSession && time.Now().Before(deadline) {
		b.runPendingUpdates()
		time.Sleep(time.Millisecond)
	}
	if b.restoringSession {
		t.Fatal("restore did not finish")
	}
	if b.selID != "new-2" || !slices.Equal(workspaceIDs(b.workspaces), []string{"new-1", "new-2"}) ||
		b.workspaces[0].Name != a.findWorkspace("s-2").Name || b.workspaces[1].Name != a.findWorkspace("s-1").Name {
		t.Fatalf("restored selection = %q, workspaces = %+v", b.selID, b.workspaces)
	}
	c := &app{layoutPath: b.layoutPath}
	c.loadLayoutState()
	if len(c.workspaceTabs) != 2 || c.workspaceTabs["new-1"] != (workspaceTabState{Color: "gold", Pinned: true}) ||
		c.workspaceTabs["new-2"] != (workspaceTabState{Color: "blue"}) {
		t.Fatalf("reloaded remapped workspace metadata = %+v", c.workspaceTabs)
	}
}

type workspaceTabTestTransport func(*http.Request) *http.Response

func (f workspaceTabTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r), nil
}
