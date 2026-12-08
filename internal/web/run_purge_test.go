package web

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"trace/internal/agent"
)

func TestRunPermanentDeleteAndHiddenManagementAPI(t *testing.T) {
	s, a := fixture(t, nil)
	snap, err := a.Create("remove history")
	if err != nil {
		t.Fatal(err)
	}
	h, path := s.Handler(), "/api/runs/"+snap.Run.ID
	request(t, h, "DELETE", path, map[string]string{"mode": "typo"}, 400)
	for _, mode := range []string{"", "hide"} {
		request(t, h, "DELETE", path, map[string]any{"mode": mode, "delete_files": true}, 400)
		request(t, h, "GET", path, nil, 200)
	}
	request(t, h, "DELETE", path, map[string]string{"mode": "hide"}, 200)
	w := request(t, h, "GET", "/api/runs?include_deleted=true", nil, 200)
	var runs []agent.Run
	if err := json.Unmarshal(w.Body.Bytes(), &runs); err != nil || len(runs) != 1 || !runs[0].Deleted {
		t.Fatalf("hidden list: %s %v", w.Body, err)
	}
	w = request(t, h, "DELETE", path, map[string]any{"mode": "permanent", "delete_files": true}, 200)
	var result struct {
		Permanent bool
		RunIDs    []string `json:"run_ids"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || !result.Permanent || len(result.RunIDs) != 1 {
		t.Fatalf("purge: %s %v", w.Body, err)
	}
	request(t, h, "GET", path, nil, 404)
	request(t, h, "GET", path+"/events", nil, 404)
	w = request(t, h, "GET", "/api/runs?include_deleted=true", nil, 200)
	if w.Body.String() != "[]\n" {
		t.Fatal(w.Body.String())
	}
}

func TestRunPermanentDeleteFilesAPIKeepsOtherRunAndSharedCAS(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("mount-safe directory deletion uses Linux fd traversal")
	}
	for _, backend := range []string{"json", "sqlite"} {
		for _, option := range []string{"omitted", "false", "true"} {
			t.Run(backend+"/"+option, func(t *testing.T) {
				root := t.TempDir()
				if backend == "sqlite" {
					if err := agent.MigrateStoreToSQLite(root); err != nil {
						t.Fatal(err)
					}
				}
				store, err := agent.NewStore(root)
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				a, err := agent.New(store, nil, "")
				if err != nil {
					t.Fatal(err)
				}
				s, err := New(a, Options{InitialConfig: Config{Context: agent.DefaultContextConfig()}})
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
				input, err := store.PutInputAttachment("shared.txt", strings.NewReader("shared-cas"))
				if err != nil {
					t.Fatal(err)
				}
				parent, err := a.Create("A", input)
				if err != nil {
					t.Fatal(err)
				}
				child, err := a.Create("A child")
				if err != nil {
					t.Fatal(err)
				}
				other, err := a.Create("B", input)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = store.Update(child.Run.ID, func(s *agent.Snapshot) error {
					s.Run.ParentRunID = parent.Run.ID
					s.Run.ParentTaskID = "child"
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				for _, snap := range []agent.Snapshot{parent, child, other} {
					dir := filepath.Join(root, "work-"+snap.Run.ID)
					if err = os.Mkdir(dir, 0700); err != nil {
						t.Fatal(err)
					}
					if err = os.WriteFile(filepath.Join(dir, "report"), []byte(snap.Run.Goal), 0600); err != nil {
						t.Fatal(err)
					}
				}
				shared := filepath.Join(t.TempDir(), "report")
				if err = os.WriteFile(shared, []byte("shared-cas"), 0600); err != nil {
					t.Fatal(err)
				}
				registered, err := store.RegisterArtifact(agent.ArtifactRegistration{Path: shared})
				if err != nil || registered.Hash != input.Hash {
					t.Fatal(registered, err)
				}
				body := map[string]any{"mode": "permanent"}
				if option != "omitted" {
					body["delete_files"] = option == "true"
				}
				reply := request(t, s.Handler(), "DELETE", "/api/runs/"+parent.Run.ID, body, 200)
				var result struct {
					Deleted           bool
					WorkdirsDeleted   int      `json:"workdirs_deleted"`
					ArtifactsRetained int      `json:"artifacts_retained"`
					RunIDs            []string `json:"run_ids"`
					CleanupWarning    string   `json:"cleanup_warning"`
				}
				if err = json.Unmarshal(reply.Body.Bytes(), &result); err != nil || !result.Deleted || len(result.RunIDs) != 2 || result.CleanupWarning != "" || result.ArtifactsRetained < 1 {
					t.Fatalf("%s: %+v %v", reply.Body, &result, err)
				}
				want := 0
				if option == "true" {
					want = 2
				}
				if result.WorkdirsDeleted != want {
					t.Fatal(result)
				}
				for _, snap := range []agent.Snapshot{parent, child} {
					path := filepath.Join(root, "work-"+snap.Run.ID, "report")
					if option == "true" {
						if _, err = os.Stat(path); !os.IsNotExist(err) {
							t.Fatal("A/child file survived", path, err)
						}
					} else {
						got, err := os.ReadFile(path)
						if err != nil || string(got) != snap.Run.Goal {
							t.Fatal(string(got), err)
						}
					}
					request(t, s.Handler(), "GET", "/api/runs/"+snap.Run.ID, nil, 404)
				}
				got, err := os.ReadFile(filepath.Join(root, "work-"+other.Run.ID, "report"))
				if err != nil || string(got) != "B" {
					t.Fatal("B report removed", string(got), err)
				}
				request(t, s.Handler(), "GET", "/api/runs/"+other.Run.ID, nil, 200)
				got, err = os.ReadFile(shared)
				if err != nil || string(got) != "shared-cas" {
					t.Fatal(string(got), err)
				}
				blob, err := store.OpenArtifact(registered.Hash)
				if err != nil {
					t.Fatal(err)
				}
				content, err := io.ReadAll(blob)
				closeErr := blob.Close()
				if err != nil || closeErr != nil || string(content) != "shared-cas" {
					t.Fatal(string(content), err, closeErr)
				}
				if got, err := store.InputAttachment(input.ID); err != nil || got.Hash != registered.Hash {
					t.Fatal(got, err)
				}
			})
		}
	}
}
