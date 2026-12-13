package environments

import (
	"slices"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

func TestPatchValidatesAndNormalizesSettings(t *testing.T) {
	name, branch, ref := "  Stage  ", "branch", "release/stage"
	e := store.Environment{State: "enabled", RefKind: "default"}
	if err := (Patch{Name: &name, RefKind: &branch, SourceRef: &ref}).Apply(&e); err != nil {
		t.Fatal(err)
	}
	if e.Name != "Stage" || e.RefKind != branch || e.SourceRef == nil || *e.SourceRef != ref {
		t.Fatalf("unexpected settings: %+v", e)
	}
	defaultRef := "default"
	if err := (Patch{RefKind: &defaultRef}).Apply(&e); err != nil || e.SourceRef != nil {
		t.Fatalf("return to default ref did not clear source_ref: %+v, %v", e, err)
	}
	invalid := "release/.hidden"
	if err := (Patch{RefKind: &branch, SourceRef: &invalid}).Apply(&e); err == nil {
		t.Fatal("accepted an invalid Git ref")
	}
}

func TestReadMasksMaintenanceToken(t *testing.T) {
	e := store.Environment{Limits: `{"memory_mb":128}`, Config: `{"maintenance":{"bypass_token":"fixture","bypass_cidrs":["127.0.0.1/32"]}}`}
	view := Read(e, true, false)
	if view.Limits.MemoryMB != 128 || !view.TrafficView || view.Maintenance.BypassToken != "" ||
		!view.Maintenance.BypassTokenConfigured || !slices.Equal(view.Maintenance.BypassCIDRs, []string{"127.0.0.1/32"}) {
		t.Fatalf("unexpected environment view: %+v", view)
	}
	if got := Read(e, false, true); got.Maintenance.BypassToken != "fixture" || got.TrafficView {
		t.Fatalf("unexpected authorized environment view: %+v", got)
	}
}
