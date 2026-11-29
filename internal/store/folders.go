package store

import (
	"context"
	"errors"
	"fmt"
)

// MaxFolderDepth is how many levels folders can be nested (a top-level folder
// is level 1).
const MaxFolderDepth = 8

var (
	// ErrFolderCycle is returned when a folder would be moved inside itself or
	// one of its own descendants.
	ErrFolderCycle = errors.New("a folder cannot be moved inside itself")
	// ErrFolderTooDeep is returned when a folder would sit below MaxFolderDepth levels.
	ErrFolderTooDeep = errors.New("folders can be nested at most 8 levels deep")
)

// foldersLockKey serialises changes to the folder tree, so two concurrent moves
// cannot each pass the cycle and depth checks and together make a cycle.
const foldersLockKey = 7301900001

// Folder groups job sources and other folders. A name is unique, ignoring case,
// among the folders that share a parent.
type Folder struct {
	ID   int64
	Name string
	// ParentID is the folder this one sits in; zero for a top-level folder.
	ParentID int64
	// Path holds the names from the top-level folder down to this one, itself included.
	Path []string
	// JobCountTotal is the number of jobs in this folder and in every folder below it.
	JobCountTotal int
}

// CreateFolder creates a top-level folder. It returns ErrDuplicate when a
// top-level folder with the same name (ignoring case) exists.
func CreateFolder(ctx context.Context, db DBTX, name string) (Folder, error) {
	return CreateFolderUnder(ctx, db, name, 0)
}

// CreateFolderUnder creates a folder inside parentID (zero for the top level).
// It returns ErrInvalidReference for an unknown parent, ErrFolderTooDeep when the
// new folder would be below MaxFolderDepth levels and ErrDuplicate when a sibling
// has the same name (ignoring case).
func CreateFolderUnder(ctx context.Context, db DBTX, name string, parentID int64) (Folder, error) {
	var created Folder
	err := inFolderTx(ctx, db, func(tx DBTX) error {
		parents, err := folderParents(ctx, tx)
		if err != nil {
			return err
		}
		if parentID != 0 {
			if _, ok := parents[parentID]; !ok {
				return ErrInvalidReference
			}
			if depthOf(parents, parentID)+1 > MaxFolderDepth {
				return ErrFolderTooDeep
			}
		}
		var parent *int64
		if parentID != 0 {
			parent = &parentID
		}
		var id int64
		if err := tx.QueryRow(ctx, "INSERT INTO folders (name, parent_id) VALUES ($1, $2) RETURNING id", name, parent).Scan(&id); err != nil {
			return mapError(err)
		}
		created = Folder{ID: id, Name: name, ParentID: parentID}
		return nil
	})
	if err != nil {
		return Folder{}, wrapFolderError("create folder", err)
	}
	created.Path = []string{created.Name}
	if created.ParentID != 0 {
		folders, err := ListFolders(ctx, db)
		if err != nil {
			return Folder{}, err
		}
		for _, f := range folders {
			if f.ID == created.ID {
				return f, nil
			}
		}
	}
	return created, nil
}

// MoveFolder moves a folder (and everything in it) inside parentID, or to the
// top level when parentID is zero. It returns ErrNotFound for an unknown folder,
// ErrInvalidReference for an unknown parent, ErrFolderCycle when the parent is
// the folder or one of its descendants, ErrFolderTooDeep when the moved tree
// would reach below MaxFolderDepth levels and ErrDuplicate when a sibling under
// the new parent has the same name (ignoring case).
func MoveFolder(ctx context.Context, db DBTX, id, parentID int64) error {
	err := inFolderTx(ctx, db, func(tx DBTX) error {
		parents, err := folderParents(ctx, tx)
		if err != nil {
			return err
		}
		if _, ok := parents[id]; !ok {
			return ErrNotFound
		}
		if parentID != 0 {
			if _, ok := parents[parentID]; !ok {
				return ErrInvalidReference
			}
			for at := parentID; at != 0; at = parents[at] {
				if at == id {
					return ErrFolderCycle
				}
			}
			if depthOf(parents, parentID)+subtreeHeight(parents, id) > MaxFolderDepth {
				return ErrFolderTooDeep
			}
		}
		var parent *int64
		if parentID != 0 {
			parent = &parentID
		}
		if _, err := tx.Exec(ctx, "UPDATE folders SET parent_id = $2 WHERE id = $1", id, parent); err != nil {
			return mapError(err)
		}
		return nil
	})
	if err != nil {
		return wrapFolderError("move folder", err)
	}
	return nil
}

// wrapFolderError adds context to an error, except the two rule errors whose
// text is shown to the person as it stands.
func wrapFolderError(context string, err error) error {
	if errors.Is(err, ErrFolderCycle) || errors.Is(err, ErrFolderTooDeep) {
		return err
	}
	return fmt.Errorf("%s: %w", context, err)
}

// ListFolders returns every folder with its parent and path, ordered by name.
func ListFolders(ctx context.Context, db DBTX) ([]Folder, error) {
	rows, err := db.Query(ctx, "SELECT id, name, coalesce(parent_id, 0) FROM folders ORDER BY lower(name), id")
	if err != nil {
		return nil, fmt.Errorf("list folders: %w", err)
	}
	defer rows.Close()
	var out []Folder
	byID := map[int64]Folder{}
	for rows.Next() {
		var f Folder
		if err := rows.Scan(&f.ID, &f.Name, &f.ParentID); err != nil {
			return nil, fmt.Errorf("scan folder: %w", err)
		}
		out = append(out, f)
		byID[f.ID] = f
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		var path []string
		for at := out[i].ID; at != 0 && len(path) <= MaxFolderDepth; at = byID[at].ParentID {
			path = append([]string{byID[at].Name}, path...)
		}
		out[i].Path = path
	}
	if err := countJobsBelow(ctx, db, out, byID); err != nil {
		return nil, err
	}
	return out, nil
}

// countJobsBelow fills JobCountTotal: each job counts once for its folder and
// once for every ancestor of it.
func countJobsBelow(ctx context.Context, db DBTX, folders []Folder, byID map[int64]Folder) error {
	rows, err := db.Query(ctx, "SELECT folder_id, count(*) FROM job_sources WHERE folder_id IS NOT NULL GROUP BY folder_id")
	if err != nil {
		return fmt.Errorf("count jobs per folder: %w", err)
	}
	defer rows.Close()
	totals := map[int64]int{}
	for rows.Next() {
		var folder int64
		var jobs int
		if err := rows.Scan(&folder, &jobs); err != nil {
			return fmt.Errorf("scan job count: %w", err)
		}
		for at, hops := folder, 0; at != 0 && hops <= MaxFolderDepth; at, hops = byID[at].ParentID, hops+1 {
			totals[at] += jobs
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range folders {
		folders[i].JobCountTotal = totals[folders[i].ID]
	}
	return nil
}

// FolderDescendants returns, for each root, the ids of every folder below it
// (children, their children, and so on). A root with none maps to nil.
func FolderDescendants(ctx context.Context, db DBTX, roots []int64) (map[int64][]int64, error) {
	parents, err := folderParents(ctx, db)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]int64, len(roots))
	for _, root := range roots {
		out[root] = nil
	}
	for id := range parents {
		for at := parents[id]; at != 0; at = parents[at] {
			if _, wanted := out[at]; wanted {
				out[at] = append(out[at], id)
			}
		}
	}
	return out, nil
}

// inFolderTx runs fn in a transaction (or savepoint) holding the folder-tree lock.
func inFolderTx(ctx context.Context, db DBTX, fn func(tx DBTX) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", int64(foldersLockKey)); err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// folderParents maps every folder id to its parent id (zero for top level).
func folderParents(ctx context.Context, db DBTX) (map[int64]int64, error) {
	rows, err := db.Query(ctx, "SELECT id, coalesce(parent_id, 0) FROM folders")
	if err != nil {
		return nil, fmt.Errorf("load folder tree: %w", err)
	}
	defer rows.Close()
	parents := map[int64]int64{}
	for rows.Next() {
		var id, parent int64
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, fmt.Errorf("scan folder tree: %w", err)
		}
		parents[id] = parent
	}
	return parents, rows.Err()
}

// depthOf is the level of a folder: 1 for a top-level folder.
func depthOf(parents map[int64]int64, id int64) int {
	depth := 0
	for at := id; at != 0; at = parents[at] {
		depth++
	}
	return depth
}

// subtreeHeight is the number of levels in the tree rooted at id, itself included.
func subtreeHeight(parents map[int64]int64, id int64) int {
	height := 1
	for other := range parents {
		for at, n := other, 0; at != 0; at, n = parents[at], n+1 {
			if at == id {
				height = max(height, n+1)
				break
			}
		}
	}
	return height
}

// EnsureFolderPath returns the id of the folder at the given path (names from
// the top level down), creating every level that does not exist yet. A level is
// found by its name ignoring case under its parent. It returns the folders it
// created, outermost first. An empty path is ErrInvalid.
func EnsureFolderPath(ctx context.Context, db DBTX, names []string) (int64, []Folder, error) {
	if len(names) == 0 {
		return 0, nil, fmt.Errorf("ensure folder path: %w: the path is empty", ErrInvalid)
	}
	var id int64
	var created []Folder
	err := inFolderTx(ctx, db, func(tx DBTX) error {
		var parent int64
		for _, name := range names {
			var found int64
			err := tx.QueryRow(ctx, "SELECT id FROM folders WHERE coalesce(parent_id, 0) = $1 AND lower(name) = lower($2)", parent, name).Scan(&found)
			switch {
			case err == nil:
			case errors.Is(mapError(err), ErrNotFound):
				folder, err := CreateFolderUnder(ctx, tx, name, parent)
				if err != nil {
					return err
				}
				created = append(created, folder)
				found = folder.ID
			default:
				return err
			}
			parent = found
		}
		id = parent
		return nil
	})
	if err != nil {
		created = nil
		return 0, nil, wrapFolderError("ensure folder path", err)
	}
	return id, created, nil
}
