package spec

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// LoadDir reads <inventoryDir>/accounts.yaml and every
// <inventoryDir>/services/*.yaml, builds the inventory, then parses each job
// file. Jobs are checked against the inventory only when the inventory itself
// is free of problems, because a broken inventory would make every job look
// wrong too. Problems carry the paths as given (inventoryDir joined with the
// file name, or the job path unchanged) and are sorted. A missing
// accounts.yaml is a problem, not an error return.
func LoadDir(inventoryDir string, jobFiles []string) (Inventory, []Job, Problems) {
	var problems Problems
	readFailure := func(path string, err error) {
		message := fmt.Sprintf("cannot read file: %v", err)
		if errors.Is(err, fs.ErrNotExist) {
			message = "file does not exist"
		}
		problems = append(problems, Problem{File: path, Message: message})
	}

	var inv Inventory
	accountsPath := filepath.Join(inventoryDir, "accounts.yaml")
	if oldPath := filepath.Join(inventoryDir, "environments.yaml"); fileExists(oldPath) {
		problems = append(problems, ReplacedEnvironmentsProblem(oldPath))
	}
	if data, err := readFile(accountsPath); err != nil {
		readFailure(accountsPath, err)
	} else {
		accounts, parseProblems := ParseAccountList(accountsPath, data)
		problems = append(problems, parseProblems...)

		servicePaths, ymlPaths, err := serviceFiles(filepath.Join(inventoryDir, "services"))
		if err != nil {
			readFailure(filepath.Join(inventoryDir, "services"), err)
		}
		var services []Service
		for _, path := range servicePaths {
			data, err := readFile(path)
			if err != nil {
				readFailure(path, err)
				continue
			}
			service, parseProblems := ParseService(path, data)
			problems = append(problems, parseProblems...)
			if len(parseProblems) > 0 {
				// A file that did not parse is only a zero Service; passing it
				// on would add problems that name no file.
				continue
			}
			services = append(services, service)
		}
		for _, path := range ymlPaths {
			problems = append(problems, YmlExtensionProblem(path))
		}

		var inventoryProblems Problems
		inv, inventoryProblems = accounts.BuildInventory(accountsPath, services)
		problems = append(problems, inventoryProblems...)
	}
	inventoryValid := len(problems) == 0

	var jobs []Job
	var jobPaths []string
	for _, path := range jobFiles {
		data, err := readFile(path)
		if err != nil {
			readFailure(path, err)
			continue
		}
		job, parseProblems := ParseJobWith(path, data, localIncludes(path))
		problems = append(problems, parseProblems...)
		if len(parseProblems) == 0 && inventoryValid {
			problems = append(problems, ValidateJob(job, inv)...)
		}
		jobs = append(jobs, job)
		jobPaths = append(jobPaths, path)
	}
	// Files of one folder that spell it differently are only a warning, as on the server.
	problems = append(problems, CheckFolderSpellings(jobPaths, jobs)...)
	return inv, jobs, problems.Sorted()
}

// localIncludes reads the steps files of the job at jobFile from the local
// folder. The parser hands it paths already checked to lie in the job file's
// folder or below it; reading through a root there also keeps a symbolic link
// from leading out of that folder.
func localIncludes(jobFile string) IncludeResolver {
	return func(resolved string) ([]byte, error) {
		jobDir := filepath.Dir(jobFile)
		relative, err := filepath.Rel(jobDir, filepath.FromSlash(resolved))
		if err != nil {
			return nil, err
		}
		root, err := os.OpenRoot(jobDir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		if info, statErr := root.Stat(relative); statErr == nil && !info.Mode().IsRegular() {
			return nil, ErrIncludeNotReadable
		}
		data, err := root.ReadFile(relative)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, ErrIncludeNotFound
		}
		return data, err
	}
}

// ReplacedEnvironmentsProblem is the problem for a leftover environments.yaml,
// which accounts.yaml replaced.
func ReplacedEnvironmentsProblem(file string) Problem {
	return Problem{File: file, Message: "environments.yaml was replaced by accounts.yaml: list each environment under its AWS account"}
}

// serviceFiles lists the *.yaml and *.yml files under dir, in folders at any
// depth, each list sorted. A missing dir is no files: accounts.yaml alone is a
// valid inventory.
func serviceFiles(dir string) (yamlPaths, ymlPaths []string, err error) {
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == dir && errors.Is(walkErr, fs.ErrNotExist) {
				return filepath.SkipDir
			}
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		switch filepath.Ext(path) {
		case ".yaml":
			yamlPaths = append(yamlPaths, path)
		case ".yml":
			ymlPaths = append(ymlPaths, path)
		}
		return nil
	})
	sort.Strings(yamlPaths)
	sort.Strings(ymlPaths)
	return yamlPaths, ymlPaths, err
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// YmlExtensionProblem is the problem for a service file named *.yml, which the
// loaders would otherwise skip without a word.
func YmlExtensionProblem(file string) Problem {
	return Problem{File: file, Message: "this file is ignored; use the .yaml extension"}
}

// readFile reads a file the user named on the command line; reading
// caller-chosen paths is the purpose of LoadDir.
func readFile(path string) ([]byte, error) {
	return os.ReadFile(path) //nolint:gosec // the path is the user's input by design
}
