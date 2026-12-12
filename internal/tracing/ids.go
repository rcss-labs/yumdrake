package tracing

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"strconv"
	"time"
)

const (
	traceIDVersion = "yumdrake-trace-v1"
	spanIDVersion  = "yumdrake-span-v1"
)

// hashParts is SHA-256 over the parts joined by a zero byte.
func hashParts(parts ...[]byte) [sha256.Size]byte {
	var buf []byte
	for i, part := range parts {
		if i > 0 {
			buf = append(buf, 0)
		}
		buf = append(buf, part...)
	}
	return sha256.Sum256(buf)
}

// RunTraceIDs returns the plan and execution trace ids of a run. Both share the
// low eight bytes, so one sampling decision covers both traces.
func RunTraceIDs(runID int64, createdAt time.Time) (plan, exec TraceID) {
	base := hashParts(
		[]byte(traceIDVersion),
		[]byte(strconv.FormatInt(runID, 10)),
		[]byte(strconv.FormatInt(createdAt.UnixMicro(), 10)),
	)
	low := base[0:8]
	planHigh := hashParts([]byte("plan"), base[:])
	execHigh := hashParts([]byte("exec"), base[:])
	copy(plan[0:8], planHigh[0:8])
	copy(plan[8:16], low)
	copy(exec[0:8], execHigh[0:8])
	copy(exec[8:16], low)
	nonZeroTrace(&plan)
	nonZeroTrace(&exec)
	return plan, exec
}

// RunSpanID returns the id of a run's root span.
func RunSpanID(runID int64) SpanID {
	sum := hashParts([]byte(spanIDVersion), []byte("run"), []byte(strconv.FormatInt(runID, 10)))
	var id SpanID
	copy(id[:], sum[0:8])
	nonZeroSpan(&id)
	return id
}

// LegSpanID returns the id of one attempt's leg span.
func LegSpanID(legID, generation int64) SpanID {
	sum := hashParts(
		[]byte(spanIDVersion),
		[]byte("leg"),
		[]byte(strconv.FormatInt(legID, 10)),
		[]byte(strconv.FormatInt(generation, 10)),
	)
	var id SpanID
	copy(id[:], sum[0:8])
	nonZeroSpan(&id)
	return id
}

// NewSpanID returns a random span id.
func NewSpanID() SpanID {
	var id SpanID
	_, _ = rand.Read(id[:])
	nonZeroSpan(&id)
	return id
}

// Sampled reports whether the trace is kept at ratio. The decision reads the
// low eight bytes of the trace id, as the OpenTelemetry SDKs do.
func Sampled(id TraceID, ratio float64) bool {
	switch {
	case ratio >= 1:
		return true
	case !(ratio > 0):
		return false
	}
	return binary.BigEndian.Uint64(id[8:16])>>1 < uint64(ratio*(1<<63))
}

// nonZeroTrace sets the last byte to 1 when the id would be all zero.
func nonZeroTrace(id *TraceID) {
	if *id == (TraceID{}) {
		id[len(id)-1] = 1
	}
}

// nonZeroSpan sets the last byte to 1 when the id would be all zero.
func nonZeroSpan(id *SpanID) {
	if *id == (SpanID{}) {
		id[len(id)-1] = 1
	}
}
