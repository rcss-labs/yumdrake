package livecheck

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	logstypes "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/rcss-labs/yumdrake/internal/awsx"
)

// errorsPattern is a CloudWatch Logs any-of filter for the usual words of a failure.
const errorsPattern = "?ERROR ?Error ?error ?Exception ?exception ?FATAL ?Fatal ?fatal ?panic ?PANIC ?Traceback"

var errorWords = regexp.MustCompile(`(?i)error|exception|fatal|panic|traceback`)

// logGroup is a log group and the region it is in.
type logGroup struct{ name, region string }

// Normalize fills in the defaults and returns ErrBadQuery for a query outside the bounds.
func (q LogQuery) Normalize() (LogQuery, error) {
	if q.Minutes == 0 {
		q.Minutes = DefaultMinutes
	}
	if q.Lines == 0 {
		q.Lines = DefaultLines
	}
	switch {
	case q.Minutes < MinMinutes || q.Minutes > MaxMinutes:
		return q, fmt.Errorf("%w: minutes must be %d to %d", ErrBadQuery, MinMinutes, MaxMinutes)
	case q.Lines < MinLines || q.Lines > MaxLines:
		return q, fmt.Errorf("%w: limit must be %d to %d", ErrBadQuery, MinLines, MaxLines)
	case len(q.Match) > MaxQueryLength:
		return q, fmt.Errorf("%w: q is at most %d characters", ErrBadQuery, MaxQueryLength)
	}
	return q, nil
}

// Logs reads the newest lines of the target's log groups: the logs block of
// the inventory when there is one, else the awslogs groups of the ECS
// service's current task definition, else the log group of each Lambda
// function. It returns ErrBadQuery for a query outside the bounds, and an
// error only when the context ends; an AWS failure is the result's Error.
func (s *Service) Logs(ctx context.Context, t Target, q LogQuery) (LogResult, error) {
	q, err := q.Normalize()
	if err != nil {
		return LogResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	out := LogResult{Groups: []string{}, Lines: []LogLine{}, ReadAt: s.cfg.Now()}

	groups, code := s.logGroups(ctx, t)
	if code != "" {
		out.Error = code
		return out, nil
	}
	if len(groups) == 0 {
		out.Error = codeNoLogs
		return out, nil
	}

	pattern := errorsPattern
	switch {
	case q.Match != "":
		pattern = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(q.Match) + `"`
	case !q.ErrorsOnly:
		pattern = ""
	}
	end := s.cfg.Now()
	var events []LogLine
	for _, g := range groups {
		out.Groups = append(out.Groups, g.name)
		cfg, err := s.cfg.Discovery.For(ctx, t.Account, g.region, sessionName)
		if err != nil {
			out.Error = errorCode(err)
			return out, nil
		}
		client := s.cfg.NewLogs(cfg)
		var token *string
		for page := 0; page < maxLogPages; page++ {
			in := &cloudwatchlogs.FilterLogEventsInput{LogGroupName: aws.String(g.name),
				StartTime: aws.Int64(end.Add(-time.Duration(q.Minutes) * time.Minute).UnixMilli()), EndTime: aws.Int64(end.UnixMilli()),
				Limit: aws.Int32(pageSize), NextToken: token}
			if pattern != "" {
				in.FilterPattern = aws.String(pattern)
			}
			res, err := client.FilterLogEvents(ctx, in)
			if err != nil {
				out.Error = errorCode(err)
				out.Lines = []LogLine{}
				return out, nil
			}
			for _, e := range res.Events {
				events = append(events, logLine(g.name, e))
			}
			if token = res.NextToken; token == nil {
				break
			}
		}
		if token != nil {
			out.Truncated, out.WindowNotReached = true, true
		}
	}
	if q.ErrorsOnly && q.Match != "" {
		kept := events[:0]
		for _, e := range events {
			if errorWords.MatchString(e.Message) {
				kept = append(kept, e)
			}
		}
		events = kept
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].At.Before(events[j].At) })

	// The newest lines that fit both bounds, walking back from the end.
	var total, first = 0, len(events)
	for first > 0 && len(events)-first < q.Lines && total+len(events[first-1].Message) <= MaxTotalBytes {
		first--
		total += len(events[first].Message)
	}
	if first > 0 {
		out.Truncated = true
	}
	out.Lines = append(out.Lines, events[first:]...)
	return out, nil
}

func logLine(group string, e logstypes.FilteredLogEvent) LogLine {
	return LogLine{At: time.UnixMilli(aws.ToInt64(e.Timestamp)).UTC(), Group: group,
		Stream: aws.ToString(e.LogStreamName), Message: clip(aws.ToString(e.Message), MaxLineLength)}
}

// logGroups resolves where the target's logs are; the second result is an AWS
// error code when that could not be read.
func (s *Service) logGroups(ctx context.Context, t Target) ([]logGroup, string) {
	var groups []logGroup
	add := func(name, region string) {
		for _, g := range groups {
			if g.name == name && g.region == region {
				return
			}
		}
		if name != "" && len(groups) < maxLogGroups {
			groups = append(groups, logGroup{name, region})
		}
	}
	ref, ecsErr := awsx.ParseECSService(t.Env.ECSService)
	switch {
	case t.Env.Logs != nil:
		region := t.Env.Logs.Region
		if region == "" && ecsErr == nil {
			region = ref.Region
		}
		add(t.Env.Logs.Group, region)
	case t.Env.HasECS() && ecsErr == nil:
		cfg, err := s.cfg.Discovery.For(ctx, ref.Account, ref.Region, sessionName)
		if err != nil {
			return nil, errorCode(err)
		}
		client := s.cfg.NewECS(cfg)
		res, err := client.DescribeServices(ctx, &ecs.DescribeServicesInput{Cluster: aws.String(ref.Cluster), Services: []string{ref.Service}})
		if err != nil {
			return nil, errorCode(err)
		}
		if len(res.Services) == 0 || res.Services[0].TaskDefinition == nil {
			return nil, "ServiceNotFound"
		}
		td, err := client.DescribeTaskDefinition(ctx, &ecs.DescribeTaskDefinitionInput{TaskDefinition: res.Services[0].TaskDefinition})
		if err != nil {
			return nil, errorCode(err)
		}
		if td.TaskDefinition != nil {
			for _, c := range td.TaskDefinition.ContainerDefinitions {
				if c.LogConfiguration == nil || string(c.LogConfiguration.LogDriver) != "awslogs" {
					continue
				}
				region := c.LogConfiguration.Options["awslogs-region"]
				if region == "" {
					region = ref.Region
				}
				add(c.LogConfiguration.Options["awslogs-group"], region)
			}
		}
	}
	if len(groups) == 0 && t.Env.Lambda != nil {
		for _, name := range functionNames(t) {
			add("/aws/lambda/"+name, t.Env.Lambda.Region)
		}
	}
	return groups, ""
}
