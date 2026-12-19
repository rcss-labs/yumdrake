package spec

import (
	"fmt"
	"path"
	"sort"
	"strings"
)

// Inventory is the validated set of environments and services. It is stored
// as JSON, so fields carry snake_case tags like the other model types.
type Inventory struct {
	Environments []Environment      `json:"environments"` // in file order
	Services     map[string]Service `json:"services"`
	// ReadOnlyAccounts have no environments: steps and versions may read from
	// them, nothing may change them. In file order.
	ReadOnlyAccounts []string `json:"read_only_accounts,omitempty"`
	// RunLocations: account id -> location name -> where run-code tasks may
	// start in that account.
	RunLocations map[string]map[string]RunLocation `json:"run_locations,omitempty"`
}

// RunLocation is where run-code tasks may start in an account.
type RunLocation struct {
	Region           string   `json:"region"`
	Cluster          string   `json:"cluster"`
	Subnets          []string `json:"subnets"`
	SecurityGroups   []string `json:"security_groups"`
	ExecutionRole    string   `json:"execution_role"`
	TaskRole         string   `json:"task_role,omitempty"`
	LogGroup         string   `json:"log_group"`
	CapacityProvider string   `json:"capacity_provider,omitempty"` // "" means FARGATE
	AssignPublicIP   bool     `json:"assign_public_ip,omitempty"`
}

// RunLocation looks up a named run location of an account.
func (inv Inventory) RunLocation(account, name string) (RunLocation, bool) {
	location, ok := inv.RunLocations[account][name]
	return location, ok
}

// Environment looks an environment up by name.
func (inv Inventory) Environment(name string) (Environment, bool) {
	for _, environment := range inv.Environments {
		if environment.Name == name {
			return environment, true
		}
	}
	return Environment{}, false
}

// ServiceNames returns the service names in sorted order.
func (inv Inventory) ServiceNames() []string {
	names := make([]string, 0, len(inv.Services))
	for name := range inv.Services {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// BuildInventory checks the rules that span files: environment and service
// uniqueness, file-name agreement, known environments, account ids and
// destination clashes. It reports every problem at once, sorted. The returned
// inventory holds the first definition of any duplicated name; callers must
// not use it when problems are returned.
func BuildInventory(accountsFile string, envs []Environment, services []Service, readOnlyAccounts ...string) (Inventory, Problems) {
	var problems Problems
	add := func(file string, line int, format string, args ...any) {
		problems = append(problems, Problem{File: file, Line: line, Message: boundMessage(fmt.Sprintf(format, args...))})
	}

	inv := Inventory{Services: map[string]Service{}, ReadOnlyAccounts: readOnlyAccounts}
	if len(envs) == 0 {
		add(accountsFile, 0, "no environments defined: at least one environment is required")
	}
	known := map[string]Environment{}
	for _, environment := range envs {
		if first, dup := known[environment.Name]; dup {
			add(accountsFile, environment.Line, "environment %q is defined more than once (first on line %d)", environment.Name, first.Line)
			continue
		}
		known[environment.Name] = environment
		inv.Environments = append(inv.Environments, environment)
	}

	// Process services in file order so "first definition wins" is stable.
	ordered := append([]Service(nil), services...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].File < ordered[j].File })

	// Each target belongs to one environment across the whole inventory: the
	// maps below remember the first environment and place that used it.
	destinations := map[string]claimed{}
	ecsServices := map[string]claimed{}
	var tomlSources []sourceUse
	// The first service to name each selector in an environment, so a second
	// one is refused: both would act on the same resources.
	selectors := map[string]string{}
	accounts := map[string]bool{}
	for _, environment := range envs {
		accounts[environment.AWSAccount] = true
	}
	for _, account := range readOnlyAccounts {
		accounts[account] = true
	}
	for _, service := range ordered {
		expected := strings.TrimSuffix(path.Base(service.File), ".yaml")
		if service.Name != expected {
			add(service.File, service.Line, "service name %q must equal the file name %q", service.Name, expected)
		}
		if first, dup := inv.Services[service.Name]; dup {
			add(service.File, service.Line, "service %q is defined more than once (also in %s)", service.Name, first.File)
		} else {
			inv.Services[service.Name] = service
		}
		if len(service.Environments) == 0 {
			add(service.File, 0, "service %q has no environments", service.Name)
			continue
		}

		if account := service.Versions.Account; account != "" && !accounts[account] {
			add(service.File, service.Line, "versions.account %q is not an account in %s", account, accountsFile)
		}
		envNames := make([]string, 0, len(service.Environments))
		for name := range service.Environments {
			envNames = append(envNames, name)
		}
		sort.Strings(envNames)
		for _, envName := range envNames {
			serviceEnv := service.Environments[envName]
			environment, ok := known[envName]
			if !ok {
				add(service.File, serviceEnv.Line, "service %q uses unknown environment %q", service.Name, envName)
				continue
			}
			if account, parsed := ecsAccount(serviceEnv.ECSService); parsed && account != environment.AWSAccount {
				add(service.File, serviceEnv.Line, "ecs_service %q is in account %q but environment %q is account %q",
					serviceEnv.ECSService, account, envName, environment.AWSAccount)
			}

			for _, block := range []struct {
				kind, noun string
				selector   *TagSelector
			}{{"ec2", "EC2 instances", serviceEnv.EC2}, {"asg", "Auto Scaling groups", serviceEnv.ASG}, {"events", "EventBridge rules", serviceEnv.Events}, {"rds", "RDS databases", serviceEnv.RDS}} {
				if block.selector == nil {
					continue
				}
				key := block.selector.LockResource(block.kind, envName)
				if first, dup := selectors[key]; dup && first != service.Name {
					add(service.File, block.selector.Line, "services %q and %q select the same %s in environment %q",
						first, service.Name, block.noun, envName)
				} else if !dup {
					selectors[key] = service.Name
				}
			}

			if block := serviceEnv.Lambda; block != nil {
				for _, key := range block.LockResources(envName) {
					if first, dup := selectors[key]; dup && first != service.Name {
						add(service.File, block.Line, "services %q and %q name the same Lambda function in environment %q", first, service.Name, envName)
					} else if !dup {
						selectors[key] = service.Name
					}
				}
			}

			claimTarget(ecsServices, add, "ecs_service", service.File, serviceEnv.Line, envName, serviceEnv.ECSService, "")

			seenEnvFiles := map[string]bool{}
			for _, file := range serviceEnv.EnvFiles {
				if seenEnvFiles[file.Name] {
					add(service.File, file.Line, "env file name %q is used more than once in %s/%s", file.Name, service.Name, envName)
				}
				seenEnvFiles[file.Name] = true
				claimTarget(destinations, add, "destination", service.File, file.Line, envName, file.Destination, "env file "+file.Source)
			}
			seenTomls := map[string]bool{}
			for _, toml := range serviceEnv.Tomls {
				if seenTomls[toml.Name] {
					add(service.File, toml.Line, "toml name %q is used more than once in %s/%s", toml.Name, service.Name, envName)
				}
				seenTomls[toml.Name] = true
				if account := toml.SourceAccount; account != "" && !accounts[account] {
					add(service.File, toml.Line, "source_account %q of toml %q is not an account in %s", account, toml.Name, accountsFile)
				}
				claimTarget(destinations, add, "destination", service.File, toml.Line, envName, toml.Destination,
					"toml "+toml.SourceAccount+" "+toml.Source)
				tomlSources = append(tomlSources, sourceUse{file: service.File, line: toml.Line, envName: envName, source: toml.Source})
			}
		}
	}
	// A source that is another environment's destination would copy that
	// environment's files; checked after every destination is known.
	for _, use := range tomlSources {
		if owner, ok := destinations[use.source]; ok && owner.envName != use.envName {
			add(use.file, use.line, "toml source %q in environment %q is a destination of environment %q (%s)",
				use.source, use.envName, owner.envName, owner.place)
		}
	}
	return inv, problems.Sorted()
}

// BuildInventory is BuildInventory for the parsed accounts file, with its run
// locations kept in the inventory.
func (list AccountList) BuildInventory(accountsFile string, services []Service) (Inventory, Problems) {
	inv, problems := BuildInventory(accountsFile, list.Environments, services, list.ReadOnly...)
	inv.RunLocations = list.RunLocations
	return inv, problems
}

// claimed is the environment and place that first used a target, and for a
// destination what is copied there.
type claimed struct {
	envName string
	place   string
	source  string
}

// sourceUse is a toml source and where it was written, kept for the check
// against destinations.
type sourceUse struct {
	file    string
	line    int
	envName string
	source  string
}

// claimTarget records a target for an environment. Using it in a second
// environment is a problem, and so is writing one destination twice in an
// environment from different sources; the message names both places. source
// says what is copied to a destination ("" for an ECS service): services that
// share one config file may each list it.
func claimTarget(claims map[string]claimed, add func(string, int, string, ...any),
	kind, file string, line int, envName, target, source string) {
	if target == "" {
		return
	}
	place := fmt.Sprintf("%s:%d", file, line)
	first, dup := claims[target]
	if !dup {
		claims[target] = claimed{envName: envName, place: place, source: source}
		return
	}
	if first.envName == envName {
		// Two services may name one ECS service in the same environment, and
		// may copy the same file to one destination; two different files may
		// not write one destination.
		if kind == "destination" && first.source != source {
			add(file, line, "%s %q in environment %q is already used at %s", kind, target, envName, first.place)
		}
		return
	}
	add(file, line, "%s %q is used under environment %q here and under environment %q at %s: each target belongs to one environment",
		kind, target, envName, first.envName, first.place)
}

// ecsAccount extracts the account id from arn:aws:ecs:<region>:<account>:service/...
func ecsAccount(arn string) (string, bool) {
	parts := strings.Split(arn, ":")
	if len(parts) < 6 || parts[0] != "arn" {
		return "", false
	}
	return parts[4], true
}
