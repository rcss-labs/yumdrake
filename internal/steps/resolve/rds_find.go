package resolve

import (
	"context"
	"sort"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// FoundDatabases is what a selector finds among RDS databases.
type FoundDatabases struct {
	// Databases are the standalone DB instances and the DB clusters that hold
	// every tag, sorted by identifier and then kind. A member instance of a
	// cluster is never one of them.
	Databases []manifest.PinnedDatabase
	// LeftOut are tagged member instances whose cluster is one of Databases:
	// the cluster is acted on and the member goes with it.
	LeftOut []manifest.LeftOutMember
	// Untagged are tagged member instances whose cluster does not match, so
	// nothing would act on them: the plan fails and says to tag the cluster.
	Untagged []manifest.LeftOutMember
}

// FindDatabases lists the standalone DB instances and DB clusters of the
// selector's region that carry every tag. Both calls are read to the last page,
// the match is made here (RDS cannot filter by tag), and databases in deleting
// are left out. The plan and the executor both use it, so what is pinned and
// what is checked are found the same way. More than a thousand resources read
// gives ErrTooManyResources.
func FindDatabases(ctx context.Context, api RDSAPI, selector spec.TagSelector) (FoundDatabases, error) {
	var instances []rdstypes.DBInstance
	var clusters []rdstypes.DBCluster
	read := 0

	var marker *string
	for {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		page, err := api.DescribeDBInstances(callCtx, &rds.DescribeDBInstancesInput{Marker: marker})
		cancel()
		if err != nil {
			return FoundDatabases{}, &CallError{API: "rds:DescribeDBInstances", Err: err}
		}
		instances = append(instances, page.DBInstances...)
		read += len(page.DBInstances)
		if read > maxFoundResources {
			return FoundDatabases{}, ErrTooManyResources
		}
		if aws.ToString(page.Marker) == "" {
			break
		}
		marker = page.Marker
	}
	marker = nil
	for {
		callCtx, cancel := context.WithTimeout(ctx, CallTimeout)
		page, err := api.DescribeDBClusters(callCtx, &rds.DescribeDBClustersInput{Marker: marker})
		cancel()
		if err != nil {
			return FoundDatabases{}, &CallError{API: "rds:DescribeDBClusters", Err: err}
		}
		clusters = append(clusters, page.DBClusters...)
		read += len(page.DBClusters)
		if read > maxFoundResources {
			return FoundDatabases{}, ErrTooManyResources
		}
		if aws.ToString(page.Marker) == "" {
			break
		}
		marker = page.Marker
	}

	var found FoundDatabases
	matchingClusters := map[string]bool{}
	for _, cluster := range clusters {
		if aws.ToString(cluster.Status) == "deleting" || !rdsHasTags(cluster.TagList, selector.Tags) {
			continue
		}
		id := aws.ToString(cluster.DBClusterIdentifier)
		matchingClusters[id] = true
		var members []string
		for _, member := range cluster.DBClusterMembers {
			members = append(members, aws.ToString(member.DBInstanceIdentifier))
		}
		sort.Strings(members)
		found.Databases = append(found.Databases, manifest.PinnedDatabase{
			ID:          id,
			Kind:        manifest.DatabaseCluster,
			Engine:      aws.ToString(cluster.Engine),
			EngineMode:  aws.ToString(cluster.EngineMode),
			State:       aws.ToString(cluster.Status),
			Members:     members,
			ReadReplica: aws.ToString(cluster.ReplicationSourceIdentifier) != "" || len(cluster.ReadReplicaIdentifiers) > 0,
		})
	}
	for _, instance := range instances {
		if aws.ToString(instance.DBInstanceStatus) == "deleting" || !rdsHasTags(instance.TagList, selector.Tags) {
			continue
		}
		id := aws.ToString(instance.DBInstanceIdentifier)
		if cluster := aws.ToString(instance.DBClusterIdentifier); cluster != "" {
			member := manifest.LeftOutMember{ID: id, Cluster: cluster}
			if matchingClusters[cluster] {
				found.LeftOut = append(found.LeftOut, member)
			} else {
				found.Untagged = append(found.Untagged, member)
			}
			continue
		}
		found.Databases = append(found.Databases, manifest.PinnedDatabase{
			ID:          id,
			Kind:        manifest.DatabaseInstance,
			Engine:      aws.ToString(instance.Engine),
			State:       aws.ToString(instance.DBInstanceStatus),
			ReadReplica: aws.ToString(instance.ReadReplicaSourceDBInstanceIdentifier) != "" || len(instance.ReadReplicaDBInstanceIdentifiers) > 0,
		})
	}
	sort.Slice(found.Databases, func(i, j int) bool {
		a, b := found.Databases[i], found.Databases[j]
		if a.ID != b.ID {
			return a.ID < b.ID
		}
		return a.Kind < b.Kind
	})
	sortMembers := func(members []manifest.LeftOutMember) {
		sort.Slice(members, func(i, j int) bool { return members[i].ID < members[j].ID })
	}
	sortMembers(found.LeftOut)
	sortMembers(found.Untagged)
	return found, nil
}

// rdsHasTags says whether the database's tags hold every wanted key and value.
func rdsHasTags(have []rdstypes.Tag, want map[string]string) bool {
	for key, value := range want {
		ok := false
		for _, tag := range have {
			if aws.ToString(tag.Key) == key && aws.ToString(tag.Value) == value {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	return true
}
