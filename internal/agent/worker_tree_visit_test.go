package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestWorkerTreeVisitProvenance(t *testing.T) {
	for _, backend := range []string{"json", "sqlite"} {
		for _, nested := range []bool{false, true} {
			depth := "direct"
			if nested {
				depth = "nested"
			}
			for _, tc := range []struct {
				name                string
				registered, current uint64
				receipt             *uint64
				observed            bool
				status              Status
				legacy, started     bool
				diagnostic          string
			}{
				{name: "legacy_no_receipt", status: StatusPaused, legacy: true},
				{name: "no_receipt", registered: 2, current: 2, status: StatusRunning},
				{name: "same_visit", registered: 2, current: 2, receipt: treeVisit(2), observed: true, status: StatusCompleted},
				{name: "old_parent_new_source", registered: 2, current: 3, receipt: treeVisit(3), observed: true, status: StatusCompleted, diagnostic: "source_settlement_ahead_of_parent"},
				{name: "new_parent_old_source", registered: 3, current: 3, receipt: treeVisit(2), observed: true, status: StatusPaused},
				{name: "started_with_old_receipt", registered: 3, current: 3, receipt: treeVisit(2), observed: true, status: StatusRunning, started: true},
				{name: "unobserved_receipt", registered: 2, current: 2, receipt: treeVisit(3), status: StatusPaused},
				{name: "zero_visit_receipt", receipt: treeVisit(0), observed: true, status: StatusCompleted},
			} {
				t.Run(backend+"/"+depth+"/"+tc.name, func(t *testing.T) {
					s, root, child, leaf := progressTreeFixture(t, backend)
					parent, source := root, child
					if nested {
						parent, source = child, leaf
					}
					updateTreeRun(t, s, parent, func(v *Snapshot) { v.Workers[0].Visit = tc.registered })
					p, err := s.ActivityWorkspace(parent)
					if err != nil {
						t.Fatal(err)
					}
					// Save the parent before the next committed registration and source.
					updateTreeRun(t, s, parent, func(v *Snapshot) { v.Workers[0].Visit = tc.current })
					at := time.Unix(1700000000, 0).UTC()
					stored := updateTreeRun(t, s, source, func(v *Snapshot) {
						v.Run.Status = tc.status
						if tc.legacy {
							v.WorkerContext = nil
						}
						if tc.receipt != nil {
							v.WorkerSettlement = &WorkerSettlement{ParentRunID: parent, TaskID: "t", WorkerID: "w", RunID: source, Visit: *tc.receipt}
							if tc.observed {
								v.WorkerSettlement.ObservedAt = at
							}
						}
						v.WorkerCheckpoint = &WorkerCheckpoint{CreatedAt: at}
						if tc.started {
							v.Requests = []ModelRequest{{ID: "new_execution", CreatedAt: at.Add(time.Second)}}
							addEvent(v, "run_started", "", nil)
						}
					})
					_, rows, err := s.ActivityWorkerTreeContext(context.Background(), p)
					if err != nil || len(rows) == 0 {
						t.Fatalf("rows=%+v err=%v", rows, err)
					}
					row := rows[0]
					if !row.Available || row.ParentVisit != tc.registered || row.SourceRunID != source || row.ParentRunID != parent || row.RunStatus != tc.status || row.SourceEventSequence != stored.Run.EventSeq || row.VisitDiagnostic != tc.diagnostic {
						t.Fatalf("registration/source provenance changed: %+v progress=%+v", row, row.WorkerTreeProgress)
					}
					if row.LastProgressAt == nil || !row.LastProgressAt.Equal(at) || row.UpdatedAt == nil || !row.UpdatedAt.Equal(stored.Run.UpdatedAt) {
						t.Fatalf("source dates attributed to registration: %+v", row.WorkerTreeProgress)
					}
					if tc.started && row.Phase != "model" {
						t.Fatalf("old receipt hid live source: %+v", row)
					}
					wantReceipt := tc.receipt != nil && tc.observed
					if (row.SourceSettlementVisit != nil) != wantReceipt || wantReceipt && *row.SourceSettlementVisit != *tc.receipt {
						t.Fatalf("receipt visit=%v want=%v observed=%v", row.SourceSettlementVisit, tc.receipt, tc.observed)
					}
					raw, err := json.Marshal(row)
					if err != nil {
						t.Fatal(err)
					}
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(raw, &fields); err != nil {
						t.Fatal(err)
					}
					if fields["visit"] != nil || fields["parent_visit"] == nil || (fields["source_settlement_visit"] != nil) != wantReceipt || (fields["visit_diagnostic"] != nil) != (tc.diagnostic != "") {
						t.Fatalf("ambiguous visit wire contract: %s", raw)
					}
					if row.SourceSettlementVisit != nil {
						*row.SourceSettlementVisit = 999
						_, again, err := s.ActivityWorkerTreeContext(context.Background(), p)
						if err != nil || len(again) == 0 || again[0].SourceSettlementVisit == nil || *again[0].SourceSettlementVisit != *tc.receipt {
							t.Fatalf("receipt pointer aliases cached header: %+v %v", again, err)
						}
					}
					// A fresh full tree uses the actual immediate parent's registration.
					_, fresh := treeRows(t, s, root)
					i := 0
					if nested {
						i = 1
					}
					if len(fresh) <= i || fresh[i].ParentVisit != tc.current || !fresh[i].Available || fresh[i].VisitDiagnostic != "" {
						t.Fatalf("projection rewrote canonical parent or gated source: %+v", fresh)
					}
					if p.Snapshot.Workers[0].Visit != tc.registered {
						t.Fatal("projection mutated saved parent")
					}
				})
			}
		}
	}
}

func treeVisit(visit uint64) *uint64 { return &visit }
