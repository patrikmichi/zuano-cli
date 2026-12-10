package evidencetest

import (
	"archive/zip"
	"encoding/json"
	"testing"
)

func TestNewBuildsASignedBundleOfSixRowsAndThreeCheckpoints(t *testing.T) {
	b := New(t, Options{})
	if len(b.Rows) != 6 || b.Volumes != 1 {
		t.Fatalf("rows %d, volumes %d", len(b.Rows), b.Volumes)
	}
	if _, ok := b.Files["evidence/index.json"]; !ok {
		t.Error("no evidence index")
	}
	if len(b.Checkpoints) != 3 {
		t.Errorf("checkpoints = %d, want one per hour", len(b.Checkpoints))
	}
	paths := b.Write()
	if len(paths) != 1 {
		t.Fatalf("paths = %v", paths)
	}
	zr, err := zip.OpenReader(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	names := map[string]bool{}
	for _, f := range zr.File {
		names[f.Name] = true
	}
	if !names["manifest.json"] || !names["manifest.sig"] {
		t.Errorf("zip entries = %v", names)
	}
}

func TestOptionsSplitPartsAndSkipCheckpoints(t *testing.T) {
	b := New(t, Options{RowsPerPart: 2, SkipCheckpoint: map[int]bool{1: true}})
	if len(b.Checkpoints) != 2 {
		t.Errorf("checkpoints = %d, want one skipped", len(b.Checkpoints))
	}
	parts := 0
	for name := range b.Files {
		if len(name) > 6 && name[:6] == "audit/" {
			parts++
		}
	}
	if parts < 3 {
		t.Errorf("audit files = %d, want the rows split in parts", parts)
	}
	raw, err := json.Marshal(b.Manifest)
	if err != nil || len(raw) == 0 {
		t.Errorf("manifest: %v", err)
	}
	if got := Hour(2).Hour(); got != 2 {
		t.Errorf("Hour(2) = %d", got)
	}
}

func TestMustPanicsOnAnError(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("must did not panic")
		}
	}()
	must(0, json.Unmarshal([]byte("{"), new(any)))
}
