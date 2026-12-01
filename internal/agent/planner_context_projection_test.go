package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestPlannerProjectionKeepsOneWorkProgressLedger(t *testing.T) {
	progress := WorkProgress{WorkReference: WorkReference{TaskID: "source", ItemID: "remaining"}, Goal: "inspect remaining scope", Status: "pending"}
	snapshot := Snapshot{Run: Run{EventSeq: 1}, Events: []Event{{Sequence: 1, Type: "asset_added"}}, Plan: PlanState{Tasks: []PlanTask{{ID: "source", Goal: "inspect scope", Status: "pending"}}, WorkProgress: []WorkProgress{progress}}}
	for round := 0; round < 2; round++ {
		observation, through := plannerContextFrom(&snapshot)
		_, body, ok := strings.Cut(observation, "\n")
		if !ok {
			t.Fatal("missing planner observation")
		}
		var view struct {
			Facts []Event `json:"new_facts"`
			Plan  struct {
				Progress []WorkProgress `json:"work_progress"`
			} `json:"plan"`
		}
		if err := json.Unmarshal([]byte(body), &view); err != nil {
			t.Fatal(err)
		}
		if strings.Count(body, `"work_progress"`) != 1 || len(view.Plan.Progress) != 1 || !reflect.DeepEqual(view.Plan.Progress[0], progress) {
			t.Fatalf("work obligations duplicated or omitted: %s", body)
		}
		if len(view.Facts) != 1-round || through != 1 {
			t.Fatalf("planner watermark did not consume observations: %+v through=%d", view.Facts, through)
		}
		snapshot.Requests = append(snapshot.Requests, ModelRequest{ID: "seen", PlannerThrough: through})
		snapshot.Responses = append(snapshot.Responses, ResponseRecord{RequestID: "seen"})
	}
}

func TestPlannerTimeLimitsDoNotComeFromTaskEstimates(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		parentTask              string
		runSeconds, treeSeconds int64
		unlimited               bool
	}{
		{"unlimited root", "", 0, 0, true},
		{"run limit", "", 600, 0, false},
		{"cumulative tree limit", "", 0, 600, false},
		{"unknown ancestor", "parent-task", 0, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := Snapshot{Run: Run{ParentTaskID: tc.parentTask, Budget: Budget{MaxSeconds: tc.runSeconds}, TreeBudget: TreeBudget{MaxSeconds: tc.treeSeconds}}, Plan: PlanState{Tasks: []PlanTask{{ID: "stage", Goal: "inspect receipt", EstimatedSeconds: 42}}}}
			obs, _ := plannerContextFrom(&s)
			_, body, _ := strings.Cut(obs, "\n")
			var data struct {
				Window struct {
					EstimateIsDeadline *bool  `json:"estimate_is_deadline"`
					TimeBudget         string `json:"time_budget"`
					TreeSeconds        *int64 `json:"tree_max_active_seconds"`
				} `json:"scheduling_window"`
			}
			if err := json.Unmarshal([]byte(body), &data); err != nil {
				t.Fatal(err)
			}
			w := data.Window
			if w.EstimateIsDeadline == nil || *w.EstimateIsDeadline || (w.TimeBudget == "no run or tree time limit") != tc.unlimited {
				t.Fatalf("misreported budget: %+v", w)
			}
			if tc.parentTask == "" && (w.TreeSeconds == nil || *w.TreeSeconds != tc.treeSeconds) || tc.parentTask != "" && w.TreeSeconds != nil {
				t.Fatalf("misreported tree budget: %+v", w)
			}
		})
	}
}
