package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Check names of rds-action; each is followed by " <step name>".
const (
	checkDatabasesFound  = "databases found"
	checkDatabaseLimit   = "database limit"
	checkClusterMembers  = "cluster members"
	checkDatabasesUsable = "databases usable"
	checkCanBeStopped    = "can be stopped"
	checkInstancesOnly   = "instances only"
)

// MaxDatabasesPerLeg is how many databases one leg of an rds-action may act on:
// each database is one call, and the snapshot output must fit.
const MaxDatabasesPerLeg = 10

// planDatabases finds the databases of an rds-action step and pins them in the
// step's plan, with the checks that fail before anything changes.
func (s *serviceRun) planDatabases(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	found := checkDatabasesFound + " " + step.Name
	limit := checkDatabaseLimit + " " + step.Name
	selector := s.t.env.RDS
	fail := func(name, detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	clients, err := s.r.clientsForAccount(ctx, s.r.run.AWSAccount, selector.Region)
	if err != nil {
		fail(found, ErrorDetail("sign-in", err))
		return
	}
	if clients.RDS == nil {
		fail(found, "this runner has no RDS client")
		return
	}
	var result FoundDatabases
	err = s.call(ctx, "rds:DescribeDBInstances", FormatTags(selector.Tags), func(ctx context.Context) (callErr error) {
		result, callErr = FindDatabases(ctx, clients.RDS, *selector)
		return callErr
	})
	switch {
	case errors.Is(err, ErrTooManyResources):
		fail(limit, fmt.Sprintf("more than %d databases match, at most %d are allowed", maxFoundResources, MaxDatabasesPerLeg))
		return
	case err != nil:
		fail(found, ErrorDetail(APIOf(err, "rds:DescribeDBInstances"), err))
		return
	}

	databases := result.Databases
	if len(databases) == 0 {
		fail(found, fmt.Sprintf("no RDS database in %s has the tags %s", selector.Region, FormatTags(selector.Tags)))
		if len(result.Untagged) > 0 {
			s.checkMembers(step, result.Untagged)
		}
		return
	}
	s.add(&s.core, found, "passed", fmt.Sprintf("%d databases in %s have the tags %s", len(databases), selector.Region, FormatTags(selector.Tags)))
	if len(databases) > MaxDatabasesPerLeg {
		fail(limit, fmt.Sprintf("%d databases match, at most %d are allowed", len(databases), MaxDatabasesPerLeg))
		return
	}
	s.add(&s.core, limit, "passed", fmt.Sprintf("%d of at most %d", len(databases), MaxDatabasesPerLeg))
	plan.Databases = databases
	plan.LeftOut = result.LeftOut

	s.checkMembers(step, result.Untagged)
	s.checkUsable(step, databases)
	switch step.Do {
	case "stop", "start":
		s.checkStoppable(step, databases)
	case "reboot":
		s.checkRebootable(step, databases)
	case "snapshot":
		s.planSnapshots(ctx, clients.RDS, step, plan)
	}
}

// checkMembers fails when a tagged member instance has a cluster that does not
// match: nothing would act on the member, so the plan says to tag the cluster.
func (s *serviceRun) checkMembers(step spec.Step, untagged []manifest.LeftOutMember) {
	name := checkClusterMembers + " " + step.Name
	if len(untagged) == 0 {
		s.add(&s.core, name, "passed", "no cluster member is selected without its cluster")
		return
	}
	details := make([]string, 0, len(untagged))
	for _, member := range untagged {
		details = append(details, fmt.Sprintf("%s belongs to cluster %s, which does not have the tags: tag the cluster", member.ID, member.Cluster))
	}
	s.add(&s.core, name, "failed", strings.Join(details, "; "))
}

// checkUsable fails on a database in a state it can never leave by itself for
// this step (see DatabaseUnusable).
func (s *serviceRun) checkUsable(step spec.Step, databases []manifest.PinnedDatabase) {
	name := checkDatabasesUsable + " " + step.Name
	var problems []string
	for _, db := range databases {
		if text := DatabaseUnusable(step.Do, db); text != "" {
			problems = append(problems, text)
		}
	}
	if len(problems) > 0 {
		s.add(&s.core, name, "failed", strings.Join(problems, "; "))
		return
	}
	s.add(&s.core, name, "passed", "every database can be acted on")
}

// checkStoppable fails on a database RDS refuses to stop or start: a read
// replica or a source of them, a Multi-AZ DB cluster, or an Aurora Serverless v1
// cluster.
func (s *serviceRun) checkStoppable(step spec.Step, databases []manifest.PinnedDatabase) {
	name := checkCanBeStopped + " " + step.Name
	var problems []string
	for _, db := range databases {
		switch {
		case db.ReadReplica:
			problems = append(problems, db.ID+" has read replicas or is one: RDS cannot stop it")
		case db.Kind == manifest.DatabaseCluster && db.EngineMode == "serverless":
			problems = append(problems, db.ID+" is an Aurora Serverless v1 cluster: RDS cannot stop it")
		case db.Kind == manifest.DatabaseCluster && !strings.HasPrefix(db.Engine, "aurora"):
			problems = append(problems, db.ID+" is a Multi-AZ DB cluster: RDS cannot stop it")
		}
	}
	if len(problems) > 0 {
		s.add(&s.core, name, "failed", strings.Join(problems, "; "))
		return
	}
	s.add(&s.core, name, "passed", "every database can be stopped and started")
}

// checkRebootable fails on a DB cluster: reboot works on instances only in this version.
func (s *serviceRun) checkRebootable(step spec.Step, databases []manifest.PinnedDatabase) {
	name := checkInstancesOnly + " " + step.Name
	var problems []string
	for _, db := range databases {
		if db.Kind == manifest.DatabaseCluster {
			problems = append(problems, db.ID+" is a cluster: reboot works on instances only in this version")
		}
	}
	if len(problems) > 0 {
		s.add(&s.core, name, "failed", strings.Join(problems, "; "))
		return
	}
	s.add(&s.core, name, "passed", "every database is an instance")
}
