package spec

import (
	"fmt"
	"sort"
	"strings"
)

// FolderSpelling is one way a folder name is written, and the job files that write it.
type FolderSpelling struct {
	Name  string
	Files []string
}

// FolderSpellingMessage says that job files spell a folder differently. It is
// the text of the warning the server and yumdrake-validate both show.
func FolderSpellingMessage(folder string, spellings []FolderSpelling) string {
	sorted := append([]FolderSpelling(nil), spellings...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	parts := make([]string, len(sorted))
	for i, spelling := range sorted {
		files := append([]string(nil), spelling.Files...)
		sort.Strings(files)
		parts[i] = fmt.Sprintf("%q in %s", spelling.Name, strings.Join(files, ", "))
	}
	return fmt.Sprintf("folder %q is spelled differently in job files: %s. The folder is renamed only when all of them agree.",
		folder, strings.Join(parts, "; "))
}

// CheckFolderSpellings returns a warning for every job file that shares a
// folder level with a file that spells it differently. The folders of two
// files are the same level when their names are equal ignoring case, from the
// top level down. files[i] is the path of jobs[i].
func CheckFolderSpellings(files []string, jobs []Job) Problems {
	type level struct {
		path      string
		spellings map[string][]string
		order     []string
	}
	levels := map[string]*level{}
	var keys []string
	for i, job := range jobs {
		if job.Folder == "" {
			continue
		}
		names := strings.Split(job.Folder, "/")
		for depth := range names {
			path := strings.Join(names[:depth+1], "/")
			key := strings.ToLower(path)
			at := levels[key]
			if at == nil {
				at = &level{path: path, spellings: map[string][]string{}}
				levels[key] = at
				keys = append(keys, key)
			}
			if _, seen := at.spellings[names[depth]]; !seen {
				at.order = append(at.order, names[depth])
			}
			at.spellings[names[depth]] = append(at.spellings[names[depth]], files[i])
		}
	}
	var problems Problems
	for _, key := range keys {
		at := levels[key]
		if len(at.spellings) < 2 {
			continue
		}
		var spellings []FolderSpelling
		var concerned []string
		for _, name := range at.order {
			spellings = append(spellings, FolderSpelling{Name: name, Files: at.spellings[name]})
			concerned = append(concerned, at.spellings[name]...)
		}
		message := FolderSpellingMessage(at.path, spellings)
		for _, file := range concerned {
			problems = append(problems, Problem{File: file, Message: message, Warning: true})
		}
	}
	return problems
}
