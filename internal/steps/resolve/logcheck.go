package resolve

import (
	"sort"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// planLogCheck records which log groups a log-check step reads. A service with
// a logs block names its group, which the plan pins. Any other service with an
// ECS service reads the awslogs groups of its current task definition when the
// leg starts, so a deploy earlier in the run is seen; what the plan finds there
// now is shown, and a task definition with none does not fail the plan. The
// plan makes no call of its own: it uses what the "service exists" check read.
func (s *serviceRun) planLogCheck(plan *manifest.StepPlan) {
	if block := s.t.env.Logs; block != nil {
		plan.LogGroups = []manifest.LogGroup{{Group: block.Group, Region: block.Region}}
		return
	}
	plan.LogsFromTaskDefinition = true
	if s.taskDefinition != nil {
		plan.LogGroups = AwslogsGroups(s.taskDefinition, s.region)
	}
}

// AwslogsGroups lists the log groups the containers of a task definition write
// to with the awslogs driver, sorted and without repeats. A container whose
// options name no region logs to defaultRegion, the service's.
func AwslogsGroups(definition *ecstypes.TaskDefinition, defaultRegion string) []manifest.LogGroup {
	seen := map[manifest.LogGroup]bool{}
	var groups []manifest.LogGroup
	for _, c := range definition.ContainerDefinitions {
		cfg := c.LogConfiguration
		if cfg == nil || cfg.LogDriver != ecstypes.LogDriverAwslogs || cfg.Options["awslogs-group"] == "" {
			continue
		}
		group := manifest.LogGroup{Group: cfg.Options["awslogs-group"], Region: cfg.Options["awslogs-region"]}
		if group.Region == "" {
			group.Region = defaultRegion
		}
		if !seen[group] {
			seen[group] = true
			groups = append(groups, group)
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Group != groups[j].Group {
			return groups[i].Group < groups[j].Group
		}
		return groups[i].Region < groups[j].Region
	})
	return groups
}
