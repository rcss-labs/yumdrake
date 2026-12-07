// Package route53recordtest is an in-memory Route 53 for the tests of the
// route53-record step. A batch is atomic, a DELETE must match the stored record
// exactly or the whole batch is refused (InvalidChangeBatch), and an UPSERT is
// refused outright, so a step that overwrites what it did not read, or sends
// an UPSERT, fails here.
package route53recordtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// ErrDropped is what a call whose reply was lost returns.
var ErrDropped = errors.New("connection reset by peer: secret detail of the drop")

// RequestID is the request id every refusal of the fake carries.
const RequestID = "REQ-1234"

// APIError is an AWS-style error with a code and an HTTP status.
type APIError struct {
	Code   string
	Status int
}

func (e *APIError) Error() string                 { return e.Code + ": secret detail" }
func (e *APIError) ErrorCode() string             { return e.Code }
func (e *APIError) ErrorMessage() string          { return "secret detail" }
func (e *APIError) ErrorFault() smithy.ErrorFault { return smithy.FaultClient }
func (e *APIError) HTTPStatusCode() int           { return e.Status }

func answered(status int, err error) error {
	return &awshttp.ResponseError{
		RequestID: RequestID,
		ResponseError: &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: err,
		},
	}
}

// Refusal is an HTTP answer with the given status whose text must never reach a log.
func Refusal(status int) error { return answered(status, errors.New("secret detail of the refusal")) }

// PriorRequestNotComplete is Route 53 saying another change is still being applied.
func PriorRequestNotComplete() error {
	return answered(http.StatusBadRequest, &types.PriorRequestNotComplete{Message: aws.String("secret detail")})
}

// Throttled is Route 53's throttling answer.
func Throttled() error {
	return answered(http.StatusBadRequest, &APIError{Code: "Throttling", Status: 400})
}

// Change is one action of a batch the fake received.
type Change struct {
	Action string
	Record types.ResourceRecordSet
}

// Batch is a ChangeResourceRecordSets call the fake received.
type Batch struct {
	Zone    string
	Comment string
	Changes []Change
	Applied bool
}

type change struct {
	polls int
}

// Fake is the in-memory Route 53. Set the exported fields before the call they are for.
type Fake struct {
	mu      sync.Mutex
	zones   map[string][]types.ResourceRecordSet
	changes map[string]*change
	calls   []string
	batches []Batch
	nextID  int

	// PollsToInSync is how many GetChange answers say PENDING before INSYNC.
	PollsToInSync int
	// BatchErrs are returned, one per ChangeResourceRecordSets call, before the batch is looked at.
	BatchErrs []error
	// DropReplies makes that many further batches apply and then fail with ErrDropped.
	DropReplies int
	// DropRequests makes that many further batches fail with ErrDropped without being applied.
	DropRequests int
	// ListErr is returned by ListResourceRecordSets; ChangeErr by GetChange.
	ListErr, ChangeErr error
	// PageSize caps the records one ListResourceRecordSets call returns (0: 100).
	PageSize int
	// BeforeBatch runs just before a batch is judged: a test uses it to change the zone
	// "from outside" between the step's read and its batch.
	BeforeBatch func(f *Fake)
}

// New returns an empty fake.
func New() *Fake {
	return &Fake{zones: map[string][]types.ResourceRecordSet{}, changes: map[string]*change{}}
}

func clone(rrs types.ResourceRecordSet) types.ResourceRecordSet {
	raw, err := json.Marshal(rrs)
	if err != nil {
		panic(fmt.Sprintf("route53recordtest: %v", err))
	}
	var out types.ResourceRecordSet
	if err := json.Unmarshal(raw, &out); err != nil {
		panic(fmt.Sprintf("route53recordtest: %v", err))
	}
	return out
}

// Bytes is the canonical text of a record set, to compare two byte for byte.
func Bytes(rrs types.ResourceRecordSet) string {
	raw, err := json.Marshal(rrs)
	if err != nil {
		panic(fmt.Sprintf("route53recordtest: %v", err))
	}
	return string(raw)
}

// Add stores copies of the records in the zone.
func (f *Fake) Add(zone string, records ...types.ResourceRecordSet) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, rrs := range records {
		f.zones[zone] = append(f.zones[zone], clone(rrs))
	}
}

// Records returns copies of the zone's records, sorted.
func (f *Fake) Records(zone string) []types.ResourceRecordSet {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]types.ResourceRecordSet, 0, len(f.zones[zone]))
	for _, rrs := range f.zones[zone] {
		out = append(out, clone(rrs))
	}
	sortRecords(out)
	return out
}

// Replace sets the record with the same name, type and set identifier as rrs,
// as if somebody else did it: no batch, no change id.
func (f *Fake) Replace(zone string, rrs types.ResourceRecordSet) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replace(zone, rrs)
}

func (f *Fake) replace(zone string, rrs types.ResourceRecordSet) {
	for i, have := range f.zones[zone] {
		if sameKey(have, rrs) {
			f.zones[zone][i] = clone(rrs)
			return
		}
	}
	f.zones[zone] = append(f.zones[zone], clone(rrs))
}

// Calls lists the calls made: "List <zone> <name> <type>", "Change <zone>", "GetChange <id>".
func (f *Fake) Calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// Count counts the calls that start with prefix.
func (f *Fake) Count(prefix string) int {
	n := 0
	for _, call := range f.Calls() {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// Batches lists the batches received, applied or not.
func (f *Fake) Batches() []Batch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Batch(nil), f.batches...)
}

func norm(name string) string { return strings.TrimSuffix(strings.ToLower(name), ".") }

func sameKey(a, b types.ResourceRecordSet) bool {
	return norm(aws.ToString(a.Name)) == norm(aws.ToString(b.Name)) && a.Type == b.Type &&
		aws.ToString(a.SetIdentifier) == aws.ToString(b.SetIdentifier)
}

// exactly says whether two record sets are the same in every field Route 53
// compares for a DELETE.
func exactly(a, b types.ResourceRecordSet) bool {
	a, b = clone(a), clone(b)
	a.Name, b.Name = aws.String(norm(aws.ToString(a.Name))), aws.String(norm(aws.ToString(b.Name)))
	if a.AliasTarget != nil {
		a.AliasTarget.DNSName = aws.String(norm(aws.ToString(a.AliasTarget.DNSName)))
	}
	if b.AliasTarget != nil {
		b.AliasTarget.DNSName = aws.String(norm(aws.ToString(b.AliasTarget.DNSName)))
	}
	return Bytes(a) == Bytes(b)
}

func sortRecords(records []types.ResourceRecordSet) {
	sort.SliceStable(records, func(i, j int) bool {
		a, b := records[i], records[j]
		if na, nb := norm(aws.ToString(a.Name)), norm(aws.ToString(b.Name)); na != nb {
			return na < nb
		}
		if a.Type != b.Type {
			return a.Type < b.Type
		}
		return aws.ToString(a.SetIdentifier) < aws.ToString(b.SetIdentifier)
	})
}

func invalidBatch(format string, args ...any) error {
	return answered(http.StatusBadRequest, &types.InvalidChangeBatch{Message: aws.String("secret detail: " + fmt.Sprintf(format, args...))})
}

// ListResourceRecordSets answers like Route 53: records in name, type, set
// identifier order from the start point on, a page at a time.
func (f *Fake) ListResourceRecordSets(_ context.Context, in *route53.ListResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	zone := aws.ToString(in.HostedZoneId)
	f.calls = append(f.calls, fmt.Sprintf("List %s %s %s", zone, aws.ToString(in.StartRecordName), in.StartRecordType))
	if f.ListErr != nil {
		return nil, f.ListErr
	}
	records, ok := f.zones[zone]
	if !ok {
		return nil, answered(http.StatusNotFound, &types.NoSuchHostedZone{Message: aws.String("secret detail")})
	}
	sorted := make([]types.ResourceRecordSet, len(records))
	copy(sorted, records)
	sortRecords(sorted)
	startName, startType, startID := norm(aws.ToString(in.StartRecordName)), string(in.StartRecordType), aws.ToString(in.StartRecordIdentifier)
	limit := f.PageSize
	if limit <= 0 {
		limit = 100
	}
	out := &route53.ListResourceRecordSetsOutput{}
	for _, rrs := range sorted {
		name := norm(aws.ToString(rrs.Name))
		before := name < startName || (name == startName && startType != "" && string(rrs.Type) < startType) ||
			(name == startName && string(rrs.Type) == startType && aws.ToString(rrs.SetIdentifier) < startID)
		if before {
			continue
		}
		if len(out.ResourceRecordSets) == limit {
			out.IsTruncated = true
			out.NextRecordName, out.NextRecordType, out.NextRecordIdentifier = rrs.Name, rrs.Type, rrs.SetIdentifier
			break
		}
		out.ResourceRecordSets = append(out.ResourceRecordSets, clone(rrs))
	}
	return out, nil
}

// ChangeResourceRecordSets applies the batch all or nothing. DELETE must match
// the stored record in every field, CREATE must not find the record, UPSERT is refused.
func (f *Fake) ChangeResourceRecordSets(_ context.Context, in *route53.ChangeResourceRecordSetsInput, _ ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error) {
	zone := aws.ToString(in.HostedZoneId)
	f.mu.Lock()
	f.calls = append(f.calls, "Change "+zone)
	hook := f.BeforeBatch
	f.mu.Unlock()
	if hook != nil {
		hook(f) // outside the lock, so that it may call Replace
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	record := Batch{Zone: zone}
	if in.ChangeBatch != nil {
		record.Comment = aws.ToString(in.ChangeBatch.Comment)
		for _, c := range in.ChangeBatch.Changes {
			record.Changes = append(record.Changes, Change{Action: string(c.Action), Record: clone(*c.ResourceRecordSet)})
		}
	}
	finish := func(applied bool) { record.Applied = applied; f.batches = append(f.batches, record) }
	if len(f.BatchErrs) > 0 {
		err := f.BatchErrs[0]
		f.BatchErrs = f.BatchErrs[1:]
		finish(false)
		return nil, err
	}
	if f.DropRequests > 0 {
		f.DropRequests--
		finish(false)
		return nil, ErrDropped
	}
	stored, ok := f.zones[zone]
	if !ok {
		finish(false)
		return nil, answered(http.StatusNotFound, &types.NoSuchHostedZone{Message: aws.String("secret detail")})
	}
	if in.ChangeBatch == nil || len(in.ChangeBatch.Changes) == 0 {
		finish(false)
		return nil, invalidBatch("empty batch")
	}
	work := make([]types.ResourceRecordSet, len(stored))
	for i, rrs := range stored {
		work[i] = clone(rrs)
	}
	for _, c := range in.ChangeBatch.Changes {
		if c.ResourceRecordSet == nil {
			finish(false)
			return nil, invalidBatch("no record set")
		}
		rrs := *c.ResourceRecordSet
		index := -1
		for i, have := range work {
			if sameKey(have, rrs) {
				index = i
			}
		}
		switch c.Action {
		case types.ChangeActionDelete:
			if index < 0 || !exactly(work[index], rrs) {
				finish(false)
				return nil, invalidBatch("the record to delete is not there as given")
			}
			work = append(work[:index], work[index+1:]...)
		case types.ChangeActionCreate:
			if index >= 0 {
				finish(false)
				return nil, invalidBatch("the record to create exists already")
			}
			work = append(work, clone(rrs))
		default:
			finish(false)
			return nil, invalidBatch("action %s is not accepted by this fake", c.Action)
		}
	}
	f.zones[zone] = work
	f.nextID++
	id := fmt.Sprintf("/change/C%d", f.nextID)
	f.changes[id] = &change{}
	finish(true)
	if f.DropReplies > 0 {
		f.DropReplies--
		return nil, ErrDropped
	}
	return &route53.ChangeResourceRecordSetsOutput{ChangeInfo: &types.ChangeInfo{Id: aws.String(id), Status: types.ChangeStatusPending}}, nil
}

// GetChange says PENDING for PollsToInSync answers, then INSYNC.
func (f *Fake) GetChange(_ context.Context, in *route53.GetChangeInput, _ ...func(*route53.Options)) (*route53.GetChangeOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.Id)
	f.calls = append(f.calls, "GetChange "+id)
	if f.ChangeErr != nil {
		return nil, f.ChangeErr
	}
	c, ok := f.changes[id]
	if !ok {
		return nil, answered(http.StatusNotFound, &types.NoSuchChange{Message: aws.String("secret detail")})
	}
	status := types.ChangeStatusInsync
	if c.polls < f.PollsToInSync {
		status = types.ChangeStatusPending
	}
	c.polls++
	return &route53.GetChangeOutput{ChangeInfo: &types.ChangeInfo{Id: in.Id, Status: status}}, nil
}
