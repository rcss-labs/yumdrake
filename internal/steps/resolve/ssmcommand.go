package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	ssmtypes "github.com/aws/aws-sdk-go-v2/service/ssm/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of ssm-command; each is followed by " <step name>".
const (
	checkManagedBySSM = "managed by Systems Manager"
	checkCommandLinux = "Linux"
	checkLongestTime  = "longest time"
	checkCommandSize  = "command size"
)

// planCommand pins the instances of an ssm-command step and checks that
// Systems Manager lists each one and can run a shell command on it. The
// command, env, concurrency and timeout are pinned with them, so the approver
// reads the numbers the executor uses.
func (s *serviceRun) planCommand(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	found := checkInstancesFound + " " + step.Name
	selector := s.t.env.EC2
	fail := func(name, detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	if selector == nil {
		fail(found, "the service has no ec2 block to choose the instances")
		return
	}
	plan.Shell, plan.Env = step.Shell, step.Env
	plan.MaxConcurrency = step.MaxConcurrency
	if plan.MaxConcurrency == 0 {
		plan.MaxConcurrency = spec.SSMDefaultConcurrency
	}
	plan.CommandTimeout = step.Timeout
	if plan.CommandTimeout == 0 {
		plan.CommandTimeout = spec.SSMDefaultTimeout
	}

	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, selector.Region)
	if err != nil {
		fail(found, ErrorDetail("sign-in", err))
		return
	}
	if clients.EC2 == nil {
		fail(found, "this runner has no EC2 client")
		return
	}
	var instances []manifest.PinnedInstance
	err = s.call(ctx, "ec2:DescribeInstances", FormatTags(selector.Tags), func(ctx context.Context) (callErr error) {
		instances, callErr = FindInstances(ctx, clients.EC2, *selector)
		return callErr
	})
	limit := checkInstanceLimit + " " + step.Name
	switch {
	case errors.Is(err, ErrTooManyResources):
		fail(limit, fmt.Sprintf("more than %d instances match, at most %d are allowed", maxFoundResources, MaxInstancesPerLeg))
		return
	case err != nil:
		fail(found, ErrorDetail("ec2:DescribeInstances", err))
		return
	case len(instances) == 0:
		fail(found, fmt.Sprintf("no instance in %s has the tags %s", selector.Region, FormatTags(selector.Tags)))
		return
	}
	s.add(&s.core, found, "passed", fmt.Sprintf("%d instances in %s have the tags %s", len(instances), selector.Region, FormatTags(selector.Tags)))
	if len(instances) > MaxInstancesPerLeg {
		fail(limit, fmt.Sprintf("%d instances match, at most %d are allowed", len(instances), MaxInstancesPerLeg))
		return
	}
	s.add(&s.core, limit, "passed", fmt.Sprintf("%d of at most %d", len(instances), MaxInstancesPerLeg))
	plan.Instances = instances

	s.checkCommandInstances(ctx, step, clients, plan)
	s.checkLongestTime(step, plan)
	s.checkCommandSize(step, plan)
}

// checkCommandInstances asks Systems Manager about the pinned ids. It fills in
// each instance's platform and ping status, then checks that every instance is
// managed and runs Linux. An instance that is listed but not Online passes with
// a note: the leg waits for it when it starts.
func (s *serviceRun) checkCommandInstances(ctx context.Context, step spec.Step, clients Clients, plan *manifest.StepPlan) {
	managed := checkManagedBySSM + " " + step.Name
	linux := checkCommandLinux + " " + step.Name
	if clients.SSM == nil {
		s.add(&s.core, managed, "failed", "this runner has no Systems Manager client")
		return
	}
	ids := make([]string, 0, len(plan.Instances))
	for _, instance := range plan.Instances {
		ids = append(ids, instance.ID)
	}
	listed := map[string]ssmtypes.InstanceInformation{}
	var token *string
	for {
		var out *ssm.DescribeInstanceInformationOutput
		err := s.call(ctx, "ssm:DescribeInstanceInformation", fmt.Sprintf("%d instances", len(ids)), func(ctx context.Context) (callErr error) {
			out, callErr = clients.SSM.DescribeInstanceInformation(ctx, &ssm.DescribeInstanceInformationInput{
				Filters:    []ssmtypes.InstanceInformationStringFilter{{Key: aws.String("InstanceIds"), Values: ids}},
				MaxResults: aws.Int32(MaxInstancesPerLeg),
				NextToken:  token,
			})
			return callErr
		})
		if err != nil {
			s.add(&s.core, managed, "failed", ErrorDetail("ssm:DescribeInstanceInformation", err))
			return
		}
		for _, info := range out.InstanceInformationList {
			listed[aws.ToString(info.InstanceId)] = info
		}
		if out.NextToken == nil || aws.ToString(out.NextToken) == "" {
			break
		}
		token = out.NextToken
	}

	var unmanaged, notLinux []string
	offline := 0
	for i := range plan.Instances {
		instance := &plan.Instances[i]
		info, ok := listed[instance.ID]
		if !ok {
			unmanaged = append(unmanaged, fmt.Sprintf("%s is not managed by Systems Manager: it needs the SSM agent and an instance profile that allows it", instance.ID))
			continue
		}
		instance.Platform = string(info.PlatformType)
		instance.PingStatus = string(info.PingStatus)
		switch {
		case instance.Platform == "":
			notLinux = append(notLinux, fmt.Sprintf("%s has no platform that Systems Manager reports; ssm-command runs shell commands on Linux only", instance.ID))
		case instance.Platform != "Linux":
			notLinux = append(notLinux, fmt.Sprintf("%s is a %s instance; ssm-command runs shell commands on Linux only", instance.ID, instance.Platform))
		}
		if instance.PingStatus != string(ssmtypes.PingStatusOnline) {
			offline++
		}
	}
	if len(unmanaged) > 0 {
		s.add(&s.core, managed, "failed", strings.Join(unmanaged, "; "))
	} else {
		detail := fmt.Sprintf("every one of the %d instances is managed by Systems Manager", len(plan.Instances))
		if offline > 0 {
			detail += "; " + offlineNote(offline, len(plan.Instances))
		}
		s.add(&s.core, managed, "passed", detail)
	}
	if len(notLinux) > 0 {
		s.add(&s.core, linux, "failed", strings.Join(notLinux, "; "))
	} else {
		s.add(&s.core, linux, "passed", "every instance listed by Systems Manager runs Linux")
	}
}

// offlineNote says how many listed instances are not Online and that the leg
// waits for them.
func offlineNote(offline, total int) string {
	if total == 1 {
		return "1 of 1 instance is not online now; the leg waits up to 2m for it when it starts"
	}
	return fmt.Sprintf("%d of %d instances are not online now; the leg waits up to 2m for them when it starts", offline, total)
}

// checkLongestTime shows how long the step could take at most, and fails
// above the six hours a leg may run.
func (s *serviceRun) checkLongestTime(step spec.Step, plan *manifest.StepPlan) {
	name := checkLongestTime + " " + step.Name
	longest := spec.SSMLongestTime(len(plan.Instances), plan.MaxConcurrency, plan.CommandTimeout)
	shape := fmt.Sprintf("%d instances, %d at a time, timeout %s", len(plan.Instances), plan.MaxConcurrency, shortDuration(plan.CommandTimeout))
	if longest > spec.SSMLongestAllowed {
		s.add(&s.core, name, "failed", fmt.Sprintf("the step could take up to %s (%s), more than the %s allowed: raise max_concurrency or lower timeout",
			shortDuration(longest), shape, shortDuration(spec.SSMLongestAllowed)))
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("the step could take up to %s (%s)", shortDuration(longest), shape))
}

// checkCommandSize fails when the script with its env is over the document
// limit. A value that still holds an output placeholder is checked again when
// the leg starts, once the outputs are filled in.
func (s *serviceRun) checkCommandSize(step spec.Step, plan *manifest.StepPlan) {
	name := checkCommandSize + " " + step.Name
	size := len(spec.SSMScript(plan.Shell, plan.Env))
	if hasOutputPlaceholder(plan.Env) {
		s.add(&s.core, name, "passed", fmt.Sprintf("the command with its env is %d bytes before the outputs are filled in; it is checked again when the leg starts", size))
		return
	}
	if size > spec.SSMScriptMaxBytes {
		s.add(&s.core, name, "failed", fmt.Sprintf("the command with its env is %d bytes once filled in, at most %d are allowed", size, spec.SSMScriptMaxBytes))
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("the command with its env is %d bytes, at most %d are allowed", size, spec.SSMScriptMaxBytes))
}

// hasOutputPlaceholder says whether an env value still holds a {steps.x.y}
// placeholder, which is filled in only when the leg starts.
func hasOutputPlaceholder(env map[string]string) bool {
	for _, value := range env {
		if len(spec.OutputRefsIn(value, spec.FillPlain)) > 0 {
			return true
		}
	}
	return false
}

// shortDuration writes a duration the way the plan reads it: 10m, 1h30m, 6h,
// without the zero seconds that Duration.String adds.
func shortDuration(d time.Duration) string {
	text := d.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}
