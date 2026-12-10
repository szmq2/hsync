package store_test

import (
	"context"
	"runtime"
	"strings"
	"testing"

	"hsync/server/internal/store"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(t.TempDir(), store.Options{})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func TestNormalizeRootPath(t *testing.T) {
	valid := map[string]string{
		"photos":    "photos",
		"./photos/": "photos",
		"a//b":      "a/b",
		`a\b`:       "a/b",
		"a/./b":     "a/b",
		"a/../b":    "b",
		".":         "",
		"a/..":      "",
		"":          "",
	}
	for in, want := range valid {
		got, err := store.NormalizeRootPath(in)
		if err != nil {
			t.Errorf("NormalizeRootPath(%q) error: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("NormalizeRootPath(%q) = %q, want %q", in, got, want)
		}
	}

	invalid := []string{
		"/abs", `\abs`, `C:\x`, "C:/x", "C:x", "..", "../x", "a/../../x", "a\x00b",
	}
	for _, in := range invalid {
		if _, err := store.NormalizeRootPath(in); err == nil {
			t.Errorf("NormalizeRootPath(%q) succeeded, want error", in)
		}
	}
}

func TestCreateSyncSetRejectsOverlappingRoots(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	create := func(id, root string) error {
		_, err := st.CreateSyncSet(ctx, id, id, root, store.ModeBidirectional, 0)
		return err
	}

	if err := create("photos", "photos"); err != nil {
		t.Fatalf("create photos: %v", err)
	}
	if err := create("sub", "photos/sub"); err == nil || !strings.Contains(err.Error(), `"photos"`) {
		t.Fatalf("overlapping child: got %v, want conflict mentioning photos", err)
	}
	if err := create("same", "photos"); err == nil || !strings.Contains(err.Error(), `"photos"`) {
		t.Fatalf("same root: got %v, want conflict mentioning photos", err)
	}
	if err := create("parent", ""); err == nil || !strings.Contains(err.Error(), `"photos"`) {
		t.Fatalf("empty root with existing set: got %v, want conflict mentioning photos", err)
	}
	if err := create("sibling", "photos2"); err != nil {
		t.Fatalf("sibling root should be allowed: %v", err)
	}

	if err := create("deep", "deep/nested"); err != nil {
		t.Fatalf("create deep: %v", err)
	}
	if err := create("ancestor", "deep"); err == nil || !strings.Contains(err.Error(), `"deep"`) {
		t.Fatalf("ancestor root: got %v, want conflict mentioning deep", err)
	}

	if runtime.GOOS == "windows" {
		if err := create("case", "PHOTOS/Sub"); err == nil || !strings.Contains(err.Error(), `"photos"`) {
			t.Fatalf("case-insensitive overlap: got %v, want conflict mentioning photos", err)
		}
	}
}

func TestCreateSyncSetEmptyRootOnlyWhenAlone(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if _, err := st.CreateSyncSet(ctx, "all", "All", "", store.ModeBidirectional, 0); err != nil {
		t.Fatalf("create whole-files set first: %v", err)
	}
	if _, err := st.CreateSyncSet(ctx, "photos", "Photos", "photos", store.ModeBidirectional, 0); err == nil || !strings.Contains(err.Error(), `"all"`) {
		t.Fatalf("set under whole-files root: got %v, want conflict mentioning all", err)
	}

	st2 := newTestStore(t)
	if _, err := st2.CreateSyncSet(ctx, "photos", "Photos", "photos", store.ModeBidirectional, 0); err != nil {
		t.Fatalf("create photos: %v", err)
	}
	if _, err := st2.CreateSyncSet(ctx, "all", "All", "", store.ModeBidirectional, 0); err == nil || !strings.Contains(err.Error(), `"photos"`) {
		t.Fatalf("empty root after photos: got %v, want conflict mentioning photos", err)
	}
}

func TestCreateSyncSetStoresNormalizedRoot(t *testing.T) {
	st := newTestStore(t)
	ss, err := st.CreateSyncSet(context.Background(), "norm", "Norm", "a//b/./", store.ModeBidirectional, 0)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if ss.RootPath != "a/b" {
		t.Fatalf("RootPath = %q, want a/b", ss.RootPath)
	}
}
