package tools

// All returns every tool, built from d.
func All(d Deps) []Tool {
	var all []Tool
	for _, group := range [][]Tool{
		jobTools(d), runTools(d), diffTools(d), approvalTools(d),
		scheduleTools(d), inventoryTools(d), docTools(d), proposeTools(d),
	} {
		all = append(all, group...)
	}
	return all
}

// Subset keeps the tools of all whose names are listed, in the order of all.
func Subset(all []Tool, names []string) []Tool {
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		wanted[name] = true
	}
	var subset []Tool
	for _, tool := range all {
		if wanted[tool.Def().Name] {
			subset = append(subset, tool)
		}
	}
	return subset
}
