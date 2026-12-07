package rdsfake

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/rds"
)

// errNotImplemented is what the lifecycle and snapshot calls return until the
// streams that own them implement them.
var errNotImplemented = errors.New("not implemented in rdsfake yet")

// lifecycleState is the state of the stop, start and reboot calls: the part of
// Fake that lifecycle.go owns. It is empty until they are implemented.
type lifecycleState struct{}

func (f *Fake) StopDBInstance(context.Context, *rds.StopDBInstanceInput, ...func(*rds.Options)) (*rds.StopDBInstanceOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) StartDBInstance(context.Context, *rds.StartDBInstanceInput, ...func(*rds.Options)) (*rds.StartDBInstanceOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) RebootDBInstance(context.Context, *rds.RebootDBInstanceInput, ...func(*rds.Options)) (*rds.RebootDBInstanceOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) StopDBCluster(context.Context, *rds.StopDBClusterInput, ...func(*rds.Options)) (*rds.StopDBClusterOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) StartDBCluster(context.Context, *rds.StartDBClusterInput, ...func(*rds.Options)) (*rds.StartDBClusterOutput, error) {
	return nil, errNotImplemented
}
