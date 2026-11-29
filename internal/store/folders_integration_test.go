//go:build integration

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
)

func mustSubfolder(t *testing.T, db DBTX, name string, parentID int64) Folder {
	t.Helper()
	f, err := CreateFolderUnder(context.Background(), db, name, parentID)
	if err != nil {
		t.Fatalf("CreateFolderUnder(%q, %d): %v", name, parentID, err)
	}
	return f
}

func TestSameFolderNameIsAllowedUnderDifferentParentsOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	backend := newFolder(t, pool, "Backend")
	frontend := newFolder(t, pool, "Frontend")
	mustSubfolder(t, pool, "Payments", backend.ID)
	mustSubfolder(t, pool, "Payments", frontend.ID)
	if _, err := CreateFolderUnder(ctx, pool, "payMENTS", backend.ID); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("same name under the same parent = %v, want ErrDuplicate", err)
	}
	// A top-level folder may reuse a nested folder's name, but not another top-level one.
	newFolder(t, pool, "Payments")
	if _, err := CreateFolder(ctx, pool, "BACKEND"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("top-level duplicate = %v, want ErrDuplicate", err)
	}
	if _, err := CreateFolderUnder(ctx, pool, "x", 999999); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("unknown parent = %v, want ErrInvalidReference", err)
	}
}

func TestListFoldersReturnsParentAndPath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	backend := newFolder(t, pool, "Backend")
	payments := mustSubfolder(t, pool, "Payments", backend.ID)
	cards := mustSubfolder(t, pool, "Cards", payments.ID)
	folders, err := ListFolders(ctx, pool)
	if err != nil {
		t.Fatalf("ListFolders: %v", err)
	}
	got := map[int64]Folder{}
	for _, f := range folders {
		got[f.ID] = f
	}
	if f := got[backend.ID]; f.ParentID != 0 || !reflect.DeepEqual(f.Path, []string{"Backend"}) {
		t.Errorf("top-level = %+v, want no parent and path [Backend]", f)
	}
	if f := got[cards.ID]; f.ParentID != payments.ID || !reflect.DeepEqual(f.Path, []string{"Backend", "Payments", "Cards"}) {
		t.Errorf("nested = %+v, want parent %d and path [Backend Payments Cards]", f, payments.ID)
	}
}

func TestMoveFolderRefusesCyclesAndTooDeepTrees(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	a := newFolder(t, pool, "A")
	b := mustSubfolder(t, pool, "B", a.ID)
	c := mustSubfolder(t, pool, "C", b.ID)

	for name, move := range map[string][2]int64{"into itself": {a.ID, a.ID}, "into a child": {a.ID, b.ID}, "into a grandchild": {a.ID, c.ID}} {
		err := MoveFolder(ctx, pool, move[0], move[1])
		if !errors.Is(err, ErrFolderCycle) || err.Error() != "a folder cannot be moved inside itself" {
			t.Errorf("%s = %v, want ErrFolderCycle", name, err)
		}
	}

	// A chain of 8 is allowed; a 9th level is not, by create or by move.
	parent := newFolder(t, pool, "L1")
	for level := 2; level <= 8; level++ {
		parent = mustSubfolder(t, pool, fmt.Sprintf("L%d", level), parent.ID)
	}
	_, err := CreateFolderUnder(ctx, pool, "L9", parent.ID)
	if !errors.Is(err, ErrFolderTooDeep) || err.Error() != "folders can be nested at most 8 levels deep" {
		t.Fatalf("create at depth 9 = %v, want ErrFolderTooDeep", err)
	}
	// Moving A (A > B > C, 3 levels) under the level-7 folder would reach level 10.
	if err := MoveFolder(ctx, pool, a.ID, parent.ID); !errors.Is(err, ErrFolderTooDeep) {
		t.Fatalf("move a deep subtree = %v, want ErrFolderTooDeep", err)
	}
	// ... and leaves nothing changed.
	folders, _ := ListFolders(ctx, pool)
	for _, f := range folders {
		if f.ID == a.ID && f.ParentID != 0 {
			t.Fatalf("A has parent %d after the refused move", f.ParentID)
		}
	}
}

func TestMoveFolderToAnotherParentAndToTheTop(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	a := newFolder(t, pool, "A")
	other := newFolder(t, pool, "Other")
	b := mustSubfolder(t, pool, "B", a.ID)
	mustSubfolder(t, pool, "B", other.ID)
	if err := MoveFolder(ctx, pool, b.ID, other.ID); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("move onto a sibling with the same name = %v, want ErrDuplicate", err)
	}
	if err := MoveFolder(ctx, pool, 999999, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("move an unknown folder = %v, want ErrNotFound", err)
	}
	if err := MoveFolder(ctx, pool, b.ID, 999999); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("move under an unknown parent = %v, want ErrInvalidReference", err)
	}
	if err := MoveFolder(ctx, pool, b.ID, 0); err != nil {
		t.Fatalf("move to the top: %v", err)
	}
	folders, _ := ListFolders(ctx, pool)
	for _, f := range folders {
		if f.ID == b.ID && (f.ParentID != 0 || !reflect.DeepEqual(f.Path, []string{"B"})) {
			t.Fatalf("B after the move = %+v, want top-level", f)
		}
	}
}

func TestFolderSubtreesListsEveryDescendant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	a := newFolder(t, pool, "A")
	b := mustSubfolder(t, pool, "B", a.ID)
	c := mustSubfolder(t, pool, "C", b.ID)
	sibling := newFolder(t, pool, "S")
	got, err := FolderDescendants(ctx, pool, []int64{a.ID, sibling.ID})
	if err != nil {
		t.Fatalf("FolderDescendants: %v", err)
	}
	if want := map[int64][]int64{a.ID: {b.ID, c.ID}, sibling.ID: nil}; !reflect.DeepEqual(sortedSets(got), sortedSets(want)) {
		t.Fatalf("FolderDescendants = %v, want %v", got, want)
	}
}

func sortedSets(m map[int64][]int64) map[int64][]int64 {
	out := map[int64][]int64{}
	for k, v := range m {
		s := append([]int64(nil), v...)
		for i := range s {
			for j := i + 1; j < len(s); j++ {
				if s[j] < s[i] {
					s[i], s[j] = s[j], s[i]
				}
			}
		}
		if len(s) == 0 {
			s = nil
		}
		out[k] = s
	}
	return out
}

func TestEnsureFolderPathFindsIgnoringCaseAndCreatesTheMissingLevels(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	backend := newFolder(t, pool, "Backend")

	id, created, err := EnsureFolderPath(ctx, pool, []string{"backend", "Payments", "Cards"})
	if err != nil {
		t.Fatalf("EnsureFolderPath: %v", err)
	}
	if len(created) != 2 || created[0].Name != "Payments" || created[0].ParentID != backend.ID || created[1].Name != "Cards" || created[1].ParentID != created[0].ID {
		t.Fatalf("created = %+v, want Payments under Backend then Cards under Payments (the existing Backend is reused whatever its case)", created)
	}
	if id != created[1].ID {
		t.Fatalf("id = %d, want the deepest folder %d", id, created[1].ID)
	}
	again, createdAgain, err := EnsureFolderPath(ctx, pool, []string{"BACKEND", "payments", "cards"})
	if err != nil || again != id || len(createdAgain) != 0 {
		t.Fatalf("second call = %d, %+v, %v, want the same folder and nothing created", again, createdAgain, err)
	}
	// The same name under another parent is a different folder.
	other, _, err := EnsureFolderPath(ctx, pool, []string{"Frontend", "Payments"})
	if err != nil || other == created[0].ID {
		t.Fatalf("Frontend/Payments = %d, %v, want a new folder", other, err)
	}
	if _, _, err := EnsureFolderPath(ctx, pool, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty path = %v, want ErrInvalid", err)
	}
}

func TestListFoldersCountsJobsBelowEachFolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	backend := newFolder(t, pool, "Backend")
	payments := mustSubfolder(t, pool, "Payments", backend.ID)
	empty := newFolder(t, pool, "Empty")
	for i, folder := range []int64{backend.ID, payments.ID, payments.ID} {
		if _, err := CreateJobSource(ctx, pool, JobSource{FolderID: folder, Repo: "acme/ops", Branch: "main", Path: fmt.Sprintf("j%d.yaml", i)}); err != nil {
			t.Fatal(err)
		}
	}
	// A job whose first sync has not set its folder yet counts nowhere.
	if _, err := CreateJobSource(ctx, pool, JobSource{Repo: "acme/ops", Branch: "main", Path: "nofolder.yaml"}); err != nil {
		t.Fatalf("CreateJobSource without a folder: %v", err)
	}
	folders, err := ListFolders(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]int{}
	for _, f := range folders {
		got[f.ID] = f.JobCountTotal
	}
	if want := map[int64]int{backend.ID: 3, payments.ID: 2, empty.ID: 0}; !reflect.DeepEqual(got, want) {
		t.Fatalf("job_count_total = %v, want %v", got, want)
	}
}

func TestSetJobFolderMovesTheJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	a, b := newFolder(t, pool, "A"), newFolder(t, pool, "B")
	job, err := CreateJobSource(ctx, pool, JobSource{Repo: "acme/ops", Branch: "main", Path: "j.yaml"})
	if err != nil || job.FolderID != 0 {
		t.Fatalf("new job = %+v, %v, want no folder", job, err)
	}
	for _, folder := range []int64{a.ID, b.ID} {
		if err := MoveJobSource(ctx, pool, job.ID, folder); err != nil {
			t.Fatal(err)
		}
		if got, _ := GetJobSource(ctx, pool, job.ID); got.FolderID != folder {
			t.Fatalf("folder = %d, want %d", got.FolderID, folder)
		}
	}
}
