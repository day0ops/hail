package marker_test

import (
	"context"
	"errors"
	"testing"

	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
	"github.com/day0ops/hail/services/ops-api/internal/marker"
)

func newStore() marker.Store {
	return marker.Store{Client: kubetest.NewFake(), Namespace: "app"}
}

func TestSetStepWritesStagedStateWithStep(t *testing.T) {
	ctx := context.Background()
	s := newStore()

	if err := s.SetStep(ctx, "resilience", 1, map[string]string{"chaosPod": "matching-v1-a"}); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
	if err := s.SetStep(ctx, "resilience", 2, nil); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
	data, err := s.Data(ctx, "resilience")
	if err != nil {
		t.Fatalf("Data: %v", err)
	}
	if data["chaosPod"] != "matching-v1-a" || data["step"] != "2" {
		t.Fatalf("data: got %v", data)
	}
	steps, err := s.Steps(ctx)
	if err != nil || steps["resilience"] != 2 {
		t.Fatalf("Steps: got %v, %v", steps, err)
	}
}

func TestStepsReportsStepUnknownForStepless(t *testing.T) {
	ctx := context.Background()
	s := newStore()
	if err := s.SetStep(ctx, "replay", 1, nil); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
	if err := s.Update(ctx, "replay", func(d map[string]string) { d["x"] = "y" }); err != nil {
		t.Fatalf("Update: %v", err)
	}
	// Corrupt the step the way a hand edit would.
	fake := s.Client.(*kubetest.Fake)
	cm := fake.All("hail.demo/marker=true")[0]
	cm.Object["data"] = map[string]any{"step": "two"}
	fake.Put(cm)

	steps, err := s.Steps(ctx)
	if err != nil || steps["replay"] != marker.StepUnknown {
		t.Fatalf("Steps: got %v, %v, want replay StepUnknown", steps, err)
	}
}

func TestUpdateKeepsStepAndNeverCreates(t *testing.T) {
	ctx := context.Background()
	s := newStore()
	if err := s.Update(ctx, "resilience", func(map[string]string) {}); !errors.Is(err, marker.ErrNoMarker) {
		t.Fatalf("Update without marker: got %v, want ErrNoMarker", err)
	}
	if data, _ := s.Data(ctx, "resilience"); data != nil {
		t.Fatalf("Update created a marker: %v", data)
	}

	if err := s.SetStep(ctx, "resilience", 1, nil); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
	err := s.Update(ctx, "resilience", func(d map[string]string) {
		d["chaosPod"] = "matching-v1-b"
		d["step"] = "9"
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	data, _ := s.Data(ctx, "resilience")
	if data["chaosPod"] != "matching-v1-b" || data["step"] != "1" {
		t.Fatalf("data: got %v, want chaosPod set and step kept at 1", data)
	}
}

// A revert that deletes the marker between Update's read and write makes
// the write fail instead of recreating the marker.
func TestUpdateRacingDeleteLeavesNoMarker(t *testing.T) {
	ctx := context.Background()
	s := newStore()
	if err := s.SetStep(ctx, "resilience", 1, map[string]string{"chaosPod": "a"}); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
	err := s.Update(ctx, "resilience", func(d map[string]string) {
		if err := s.Delete(ctx, "resilience"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		d["chaosPod"] = "b"
	})
	if !errors.Is(err, marker.ErrNoMarker) {
		t.Fatalf("Update: got %v, want ErrNoMarker", err)
	}
	if data, _ := s.Data(ctx, "resilience"); data != nil {
		t.Fatalf("marker recreated: %v", data)
	}
}

func TestUpdateRacingWriteConflicts(t *testing.T) {
	ctx := context.Background()
	s := newStore()
	if err := s.SetStep(ctx, "resilience", 1, nil); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
	err := s.Update(ctx, "resilience", func(map[string]string) {
		if err := s.SetStep(ctx, "resilience", 2, nil); err != nil {
			t.Fatalf("SetStep: %v", err)
		}
	})
	if !errors.Is(err, marker.ErrConflict) {
		t.Fatalf("Update: got %v, want ErrConflict", err)
	}
	if data, _ := s.Data(ctx, "resilience"); data["step"] != "2" {
		t.Fatalf("stale Update overwrote the newer step: %v", data)
	}
}

func TestStage(t *testing.T) {
	if err := marker.Stage(context.Background(), "chaosPod", "a"); !errors.Is(err, marker.ErrNotStaging) {
		t.Fatalf("Stage outside a step: got %v, want ErrNotStaging", err)
	}
	ctx, staged := marker.WithStaging(context.Background())
	if err := marker.Stage(ctx, "step", "3"); !errors.Is(err, marker.ErrReserved) {
		t.Fatalf("Stage(step): got %v, want ErrReserved", err)
	}
	if err := marker.Stage(ctx, "chaosPod", "a"); err != nil || staged["chaosPod"] != "a" {
		t.Fatalf("Stage: got %v, staged %v", err, staged)
	}
}
