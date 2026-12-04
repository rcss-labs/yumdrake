package resolve

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of cf-origin and restore-cf-origin; each is followed by " <step name>"
// (for a restore, the name of the source step).
const (
	checkBehaviourExists    = "behaviour exists"
	checkOriginExists       = "origin exists"
	checkBehaviourUnchanged = "behaviour unchanged"
	checkPreviousOrigin     = "previous origin exists"
)

// BehaviourTarget points at the TargetOriginId of a behaviour of the
// distribution: "default" is the default behaviour, anything else the cache
// behaviour whose path pattern is exactly that. It is nil when there is none.
func BehaviourTarget(config *cftypes.DistributionConfig, behaviour string) **string {
	if config == nil {
		return nil
	}
	if behaviour == spec.DefaultBehaviour {
		if config.DefaultCacheBehavior == nil {
			return nil
		}
		return &config.DefaultCacheBehavior.TargetOriginId
	}
	if config.CacheBehaviors != nil {
		for i := range config.CacheBehaviors.Items {
			if aws.ToString(config.CacheBehaviors.Items[i].PathPattern) == behaviour {
				return &config.CacheBehaviors.Items[i].TargetOriginId
			}
		}
	}
	return nil
}

// BehaviourNames lists the behaviours of the distribution as a job names them:
// "default" first, then the path patterns in the order CloudFront keeps them.
func BehaviourNames(config *cftypes.DistributionConfig) []string {
	names := []string{spec.DefaultBehaviour}
	if config != nil && config.CacheBehaviors != nil {
		for _, behaviour := range config.CacheBehaviors.Items {
			names = append(names, aws.ToString(behaviour.PathPattern))
		}
	}
	return names
}

// OriginIDs lists the ids of the origins of the distribution.
func OriginIDs(config *cftypes.DistributionConfig) []string {
	var ids []string
	if config != nil && config.Origins != nil {
		for _, origin := range config.Origins.Items {
			ids = append(ids, aws.ToString(origin.Id))
		}
	}
	return ids
}

// OriginGroupIDs lists the ids of the origin groups of the distribution.
func OriginGroupIDs(config *cftypes.DistributionConfig) []string {
	var ids []string
	if config != nil && config.OriginGroups != nil {
		for _, group := range config.OriginGroups.Items {
			ids = append(ids, aws.ToString(group.Id))
		}
	}
	return ids
}

// TargetKind says what id is in the distribution: "origin", "origin group" or "" when it is neither.
// CloudFront accepts either as the target of a behaviour.
func TargetKind(config *cftypes.DistributionConfig, id string) string {
	for _, origin := range OriginIDs(config) {
		if origin == id {
			return "origin"
		}
	}
	for _, group := range OriginGroupIDs(config) {
		if group == id {
			return "origin group"
		}
	}
	return ""
}

// TargetsText lists what a behaviour may target, for a refusal.
func TargetsText(config *cftypes.DistributionConfig) string {
	text := "origins " + Quoted(OriginIDs(config))
	if groups := OriginGroupIDs(config); len(groups) > 0 {
		text += " and origin groups " + Quoted(groups)
	}
	return text
}

// Quoted writes each name in double quotes, separated by commas.
func Quoted(names []string) string {
	quoted := make([]string, len(names))
	for i, name := range names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	return strings.Join(quoted, ", ")
}

// readDistribution reads the configuration of a distribution of the account in
// the ARN, as one logged call. problem says why there is none.
func (s *serviceRun) readDistribution(ctx context.Context, arn string) (config *cftypes.DistributionConfig, etag, id, problem string, ok bool) {
	account, _ := spec.DistributionAccount(arn)
	id, _ = spec.DistributionID(arn)
	clients, err := s.r.clientsForAccount(ctx, account, cloudFrontRegion)
	if err != nil {
		return nil, "", id, ErrorDetail("sign-in", err), false
	}
	if clients.CloudFront == nil {
		return nil, "", id, "the CloudFront client is not available", false
	}
	var out *cloudfront.GetDistributionConfigOutput
	err = s.call(ctx, "cloudfront:GetDistributionConfig", id, func(ctx context.Context) (callErr error) {
		out, callErr = clients.CloudFront.GetDistributionConfig(ctx, &cloudfront.GetDistributionConfigInput{Id: aws.String(id)})
		return callErr
	})
	switch {
	case err != nil:
		return nil, "", id, ErrorDetail("cloudfront:GetDistributionConfig", err), false
	case out.DistributionConfig == nil || aws.ToString(out.ETag) == "":
		return nil, "", id, "cloudfront:GetDistributionConfig answered without a configuration", false
	}
	return out.DistributionConfig, aws.ToString(out.ETag), id, "", true
}

// planOrigin reads the distribution and pins what a cf-origin step switches:
// the origin the behaviour uses now, the origin it is switched to and the
// version of the configuration. It changes nothing.
func (s *serviceRun) planOrigin(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	account, _ := spec.DistributionAccount(step.Distribution)
	exists := checkDistributionExists + " " + step.Name
	config, etag, id, problem, ok := s.readDistribution(ctx, step.Distribution)
	if !ok {
		plan.Unreadable = true
		s.add(&s.core, exists, "failed", problem)
		return
	}
	s.add(&s.core, exists, "passed", fmt.Sprintf("distribution %s exists in account %s (configuration version %s)", id, account, etag))

	behaviourCheck := checkBehaviourExists + " " + step.Name
	field := BehaviourTarget(config, step.Behaviour)
	if field == nil {
		plan.Unreadable = true
		s.add(&s.core, behaviourCheck, "failed", fmt.Sprintf("distribution %s has no behaviour %q; it has %s", id, step.Behaviour, Quoted(BehaviourNames(config))))
		return
	}
	now := aws.ToString(*field)
	originCheck := checkOriginExists + " " + step.Name
	origins := OriginIDs(config)
	kind := TargetKind(config, step.Origin)
	if kind == "" {
		plan.Unreadable = true
		s.add(&s.core, originCheck, "failed", fmt.Sprintf("distribution %s has no origin or origin group %q; it has %s", id, step.Origin, TargetsText(config)))
		return
	}
	plan.CFOrigin = &manifest.PlannedOrigin{Behaviour: step.Behaviour, Now: now, Target: step.Origin, ETag: etag, Unchanged: now == step.Origin, Origins: origins,
		NowGroup: TargetKind(config, now) == "origin group", TargetGroup: kind == "origin group"}
	if now == step.Origin {
		s.add(&s.core, behaviourCheck, "passed", fmt.Sprintf("the behaviour already uses origin %q", now))
	} else {
		s.add(&s.core, behaviourCheck, "passed", fmt.Sprintf("behaviour %q uses origin %q now and will use origin %q", step.Behaviour, now, step.Origin))
	}
	s.add(&s.core, originCheck, "passed", fmt.Sprintf("%s %q exists in distribution %s", kind, step.Origin, id))
}

// restoreOrigin plans the restore of one switch of the run being restored: the
// behaviour must still use the origin that run set, and the origin it used
// before must still exist. It is read again when the step runs.
func (s *serviceRun) restoreOrigin(ctx context.Context, src engine.OriginSource) {
	run := s.t.restore.run
	unchanged := checkBehaviourUnchanged + " " + src.Step
	previous := checkPreviousOrigin + " " + src.Step
	plan := manifest.StepPlan{Name: engine.RestoreCFOriginStepName(src.Step), Use: engine.RestoreCFOriginUse, Distribution: src.Distribution, Unreadable: true}
	defer func() { s.svc.Steps = append(s.svc.Steps, plan) }()

	config, etag, id, problem, ok := s.readDistribution(ctx, src.Distribution)
	if !ok {
		s.add(&s.core, unchanged, "failed", problem)
		return
	}
	pin := &manifest.RestoreCFOrigin{SourceRun: run, SourceStep: src.Step, Behaviour: src.Behaviour, BackTo: src.From, SetOrigin: src.To, ETag: etag}
	plan.RestoreCFOrigin = pin
	field := BehaviourTarget(config, src.Behaviour)
	if field == nil {
		s.add(&s.core, unchanged, "failed", fmt.Sprintf("behaviour %q no longer exists in distribution %s", src.Behaviour, id))
		return
	}
	pin.Now = aws.ToString(*field)
	if pin.Now != src.To {
		s.add(&s.core, unchanged, "failed", fmt.Sprintf("behaviour %q uses origin %q now, not origin %q that run #%d set: it was changed since, so it is left as it is", src.Behaviour, pin.Now, src.To, run))
		return
	}
	s.add(&s.core, unchanged, "passed", fmt.Sprintf("behaviour %q still uses origin %q, which run #%d set", src.Behaviour, src.To, run))

	pin.SetGroup = TargetKind(config, src.To) == "origin group"
	if kind := TargetKind(config, src.From); kind != "" {
		pin.BackToGroup = kind == "origin group"
		s.add(&s.core, previous, "passed", fmt.Sprintf("%s %q exists in distribution %s; Restore points behaviour %q back at it", kind, src.From, id, src.Behaviour))
		plan.Unreadable = false
		return
	}
	s.add(&s.core, previous, "failed", fmt.Sprintf("origin %q no longer exists in distribution %s; it has %s", src.From, id, TargetsText(config)))
}
