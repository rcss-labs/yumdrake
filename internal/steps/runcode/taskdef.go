package runcode

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// taskShape is everything that makes one task definition differ from another.
type taskShape struct {
	Image        string `json:"image"`
	CPU          int    `json:"cpu"`
	Memory       int    `json:"memory"`
	ExecutionARN string `json:"execution_role"`
	TaskARN      string `json:"task_role"`
	LogGroup     string `json:"log_group"`
	Region       string `json:"region"`
	Arch         string `json:"arch"`
	// Secrets are the secrets ECS gives the container, by variable name and
	// ARN, sorted by name. Never a value.
	Secrets []secretRef `json:"secrets,omitempty"`
}

type secretRef struct {
	Name      string `json:"name"`
	ValueFrom string `json:"value_from"`
}

func (l *leg) shape() taskShape {
	cfg := l.x.d.Config
	return taskShape{
		Image: l.plan.Image, CPU: l.plan.CPU, Memory: l.plan.Memory,
		ExecutionARN: cfg.ExecutionRoleARN, TaskARN: cfg.TaskRoleARN, LogGroup: cfg.LogGroup,
		Region: l.x.d.Region, Arch: cfg.CPUArchitecture,
		Secrets: l.secretRefs(),
	}
}

func (l *leg) secretRefs() []secretRef {
	var refs []secretRef
	for _, secret := range l.plan.Secrets {
		refs = append(refs, secretRef{Name: secret.Env, ValueFrom: secret.ARN})
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Name < refs[j].Name })
	return refs
}

// containerSecrets is the Secrets field of the container definition.
func containerSecrets(refs []secretRef) []ecstypes.Secret {
	var out []ecstypes.Secret
	for _, ref := range refs {
		out = append(out, ecstypes.Secret{Name: aws.String(ref.Name), ValueFrom: aws.String(ref.ValueFrom)})
	}
	return out
}

func secretsMatch(have []ecstypes.Secret, want []secretRef) bool {
	if len(have) != len(want) {
		return false
	}
	got := map[string]string{}
	for _, s := range have {
		got[aws.ToString(s.Name)] = aws.ToString(s.ValueFrom)
	}
	for _, ref := range want {
		if got[ref.Name] != ref.ValueFrom {
			return false
		}
	}
	return true
}

// taskFamily names the task definition of a shape: the same image, size, roles
// and log group always give the same family, so a definition is reused.
func taskFamily(s taskShape) string {
	raw, _ := json.Marshal(s)
	sum := sha256.Sum256(raw)
	return "yumdrake-run-code-" + hex.EncodeToString(sum[:])[:12]
}

// entryPoint makes the command the task is started with a script for sh,
// whatever ENTRYPOINT the image has.
var entryPoint = []string{"sh", "-c"}

func matches(def *ecstypes.TaskDefinition, s taskShape) bool {
	if def == nil || def.Status != ecstypes.TaskDefinitionStatusActive || len(def.ContainerDefinitions) != 1 {
		return false
	}
	c := def.ContainerDefinitions[0]
	options := map[string]string{}
	if c.LogConfiguration != nil {
		options = c.LogConfiguration.Options
	}
	arch := ecstypes.CPUArchitecture("")
	if def.RuntimePlatform != nil {
		arch = def.RuntimePlatform.CpuArchitecture
	}
	return aws.ToString(c.Image) == s.Image && aws.ToString(c.Name) == containerName &&
		aws.ToString(def.Cpu) == strconv.Itoa(s.CPU) && aws.ToString(def.Memory) == strconv.Itoa(s.Memory) &&
		aws.ToString(def.ExecutionRoleArn) == s.ExecutionARN && aws.ToString(def.TaskRoleArn) == s.TaskARN &&
		options["awslogs-group"] == s.LogGroup && options["awslogs-stream-prefix"] == logStreamPref &&
		string(arch) == s.Arch && len(c.EntryPoint) == 2 && c.EntryPoint[0] == entryPoint[0] && c.EntryPoint[1] == entryPoint[1] &&
		len(c.Environment) == 0 && secretsMatch(c.Secrets, s.Secrets)
}

// taskDefinition returns the ARN of an ACTIVE definition with the shape's
// settings, registering one when there is none.
func (l *leg) taskDefinition(spot int) (string, *queue.Outcome) {
	s := l.shape()
	family := taskFamily(s)
	look := func() (string, error) {
		callCtx, cancel := l.callContext()
		defer cancel()
		out, err := l.x.d.ECS.DescribeTaskDefinition(callCtx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: aws.String(family)})
		if err != nil {
			if isRefusal(err) { // ECS answers 400 for a family it does not know
				return "", nil
			}
			return "", err
		}
		if matches(out.TaskDefinition, s) {
			return aws.ToString(out.TaskDefinition.TaskDefinitionArn), nil
		}
		return "", nil
	}
	found, err := look()
	if err != nil {
		return "", l.readFailed("the task definition", "ecs:DescribeTaskDefinition", err)
	}
	if found != "" {
		return found, nil
	}

	var registered string
	call := func(ctx context.Context) (any, error) {
		out, err := l.x.d.ECS.RegisterTaskDefinition(ctx, &ecs.RegisterTaskDefinitionInput{
			Family:                  aws.String(family),
			Cpu:                     aws.String(strconv.Itoa(s.CPU)),
			Memory:                  aws.String(strconv.Itoa(s.Memory)),
			NetworkMode:             ecstypes.NetworkModeAwsvpc,
			RequiresCompatibilities: []ecstypes.Compatibility{ecstypes.CompatibilityFargate},
			ExecutionRoleArn:        aws.String(s.ExecutionARN),
			TaskRoleArn:             optional(s.TaskARN),
			RuntimePlatform: &ecstypes.RuntimePlatform{
				OperatingSystemFamily: ecstypes.OSFamilyLinux, CpuArchitecture: ecstypes.CPUArchitecture(s.Arch),
			},
			ContainerDefinitions: []ecstypes.ContainerDefinition{{
				Name: aws.String(containerName), Image: aws.String(s.Image), Essential: aws.Bool(true),
				EntryPoint: entryPoint,
				Secrets:    containerSecrets(s.Secrets),
				LogConfiguration: &ecstypes.LogConfiguration{
					LogDriver: ecstypes.LogDriverAwslogs,
					Options: map[string]string{
						"awslogs-group": s.LogGroup, "awslogs-region": s.Region, "awslogs-stream-prefix": logStreamPref,
					},
				},
			}},
		})
		if err != nil {
			return nil, err
		}
		registered = aws.ToString(out.TaskDefinition.TaskDefinitionArn)
		return registered, nil
	}
	key := fmt.Sprintf("%s:%d:%d:%d", opRegisterTask, l.task.Leg.ID, l.task.Leg.Attempt, spot) + l.tryTag()
	a := l.once(opRegisterTask, key, map[string]string{"family": family}, call)
	if errors.Is(a.err, runner.ErrAmbiguous) || (a.err != nil && !a.refuse && a.fnRan) {
		// Registering twice only makes a new revision; look first, then register again.
		if again, err := look(); err == nil && again != "" {
			return again, nil
		}
		if errors.Is(a.err, runner.ErrAmbiguous) {
			a = l.once(opRegisterTask, key+":retry", map[string]string{"family": family}, call)
		}
	}
	if a.err != nil {
		return "", l.refusedStart(a, "register the task definition", "ecs:RegisterTaskDefinition")
	}
	if !a.fnRan {
		_ = json.Unmarshal(a.op, &registered)
	}
	if registered == "" {
		again, err := look()
		if err != nil || again == "" {
			out := end("unknown", "could not confirm the task definition", "")
			return "", &out
		}
		registered = again
	}
	l.env.Log("info", "Registered the task definition "+family+".")
	return registered, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return aws.String(s)
}

func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	l.env.Log("error", fmt.Sprintf("%s could not be read (%s).", what, codeOf(err)))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	out := end(state, "could not read "+what+": "+codeOf(err), resolve.ErrorDetail(api, err))
	return &out
}
