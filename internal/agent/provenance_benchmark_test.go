package agent

import (
	"fmt"
	"strings"
	"testing"
)

// Component fixture: repeated parent provenance reads, not a score or RSS claim.
func BenchmarkProvenanceRepeatedSources(b *testing.B) {
	store, err := NewStore(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	defer store.Close()
	parent, err := store.Create("parent history fixture", "", "")
	if err != nil {
		b.Fatal(err)
	}
	var tasks []PlanTask
	var workers []AgentWorker
	for i := 0; i < 12; i++ {
		taskID := fmt.Sprint("task-", i)
		child, err := store.Create("child history fixture", "", "")
		if err != nil {
			b.Fatal(err)
		}
		_, err = store.Update(child.Run.ID, func(s *Snapshot) error {
			s.Run.ParentRunID, s.Run.ParentTaskID, s.Run.Status = parent.Run.ID, taskID, StatusCompleted
			for request := 0; request < 30; request++ {
				messages := make([]Message, 8)
				for m := range messages {
					messages[m] = Message{Role: "user", Content: strings.Repeat(fmt.Sprint(m), 512)}
				}
				s.Requests = append(s.Requests, ModelRequest{ID: fmt.Sprint("request-", request), Messages: messages})
			}
			return nil
		})
		if err != nil {
			b.Fatal(err)
		}
		workerID := fmt.Sprint("worker-", i)
		tasks = append(tasks, PlanTask{ID: taskID, Goal: "read saved child", Status: "completed", WorkerID: workerID, ChildRunID: child.Run.ID})
		workers = append(workers, AgentWorker{ID: workerID, TaskID: taskID, RunID: child.Run.ID, Status: "completed", CleanupStatus: "completed"})
	}
	if _, err = store.Update(parent.Run.ID, func(s *Snapshot) error { s.Plan.Tasks = tasks; s.Workers = workers; return nil }); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		loaded, err := store.Load(parent.Run.ID)
		if err != nil {
			b.Fatal(err)
		}
		for _, task := range loaded.Plan.Tasks {
			if task.Status != "completed" {
				b.Fatalf("fixture lost settled source: %+v", task)
			}
		}
	}
}
