package queue

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// reasonNoOutput is the reason of a captured unit's attempt that exited 0
// having produced nothing at all (the maintainer, 2026-11-24: "Why would
// we return fine for a zero output task?" and "failing to output anything
// is itself an error"). It is an ordinary failed attempt, retried within
// the job's budget.
const reasonNoOutput = "NoOutput"

// controlOutputs are what a unit produces through its control directory
// (.c4/), which capture keeps out of the changeset: each is output.
var controlOutputs = []string{c4v1.AnnotationOutputSummary, c4v1.AnnotationOutputVerdict, c4v1.AnnotationOutputExpand,
	c4v1.AnnotationOutputMeasure, c4v1.AnnotationOutputCheckpoint, c4v1.AnnotationOutputBranch}

// producedNothing judges a captured unit's attempt that exited 0. It is
// nothing at all only when the unit has had no fold since it was released
// (a resumed unit's earlier attempts count, from the job's fold log, which
// a restart reads back) and, on this attempt, its node states every fact
// and they are all nothing: no changeset, no file rewritten with the same
// bytes (reused=0), and no control output.
//
// It does not judge (judged false) a unit whose node does not state reused
// (a node from before it), a job with no store, or a unit requeued while
// its fold count could not be read, or across a restart since its
// requeue (the count at the requeue is kept in memory): unknown is not
// zero. wait is true when the fold log cannot be read yet.
//
// A KNOWN CASE it gets wrong, left so: an attempt that only rewrote files
// with the same bytes (no changeset, so no fold), then yielded, then a
// resumed attempt that added nothing. Only the last attempt's reused is
// known, so the unit fails though it produced output; covering it would
// take a new stored fact per attempt. It fails loudly, and a retry within
// the budget rewrites and passes (TestKnownCaseARewriteOnlyYieldThenNothingFails).
func (q *Queue) producedNothing(ctx context.Context, v *view, idx int, p *corev1.Pod) (nothing, wait bool) {
	if p.Annotations[c4v1.AnnotationOutputChangeset] != "" {
		return false, false
	}
	for _, k := range controlOutputs {
		if p.Annotations[k] != "" {
			return false, false
		}
	}
	reused, stated := reusedOf(p.Annotations[c4v1.AnnotationOutputChanges])
	if !stated || reused > 0 {
		return false, false
	}
	n, known, wait := q.unitFolds(ctx, v, idx)
	if wait || !known {
		return false, wait
	}
	m := v.mem
	if base, ok := m.foldBase[idx]; ok {
		if base < 0 {
			return false, false // requeued while the count could not be read
		}
		n -= base
	}
	return n == 0, false
}

// unitFolds counts unit idx's folds in the job's fold log. known is false
// with no store to read it from; wait is true while it cannot be read.
func (q *Queue) unitFolds(ctx context.Context, v *view, idx int) (n int, known, wait bool) {
	if q.Stores == nil {
		return 0, false, false
	}
	st, err := q.Stores(ctx, v.project)
	if err != nil {
		return 0, false, true
	}
	if st == nil {
		return 0, false, false
	}
	if err := q.loadOutput(ctx, st, v); err != nil {
		return 0, false, true
	}
	for _, f := range v.mem.out.folds {
		if f.Unit == idx {
			n++
		}
	}
	return n, true, false
}

// reusedOf reads the node's output-changes string ("added=N modified=N
// deleted=N bytes=N reused=N"). stated is false unless every count is
// there, reused included: a node from before reused was carried is not
// judged.
func reusedOf(changes string) (reused int, stated bool) {
	got := map[string]int{}
	for _, kv := range strings.Fields(changes) {
		k, val, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if n, err := strconv.Atoi(val); err == nil {
			got[k] = n
		}
	}
	for _, k := range []string{"added", "modified", "deleted", "reused"} {
		if _, ok := got[k]; !ok {
			return 0, false
		}
	}
	return got["reused"], true
}

// noOutput counts a NoOutput attempt as a failed one: retried within the
// job's budget, failed past it, with a cause that says what the unit did
// not do and what a person can change. No node is blamed.
func (m *jobMem) noOutput(j *c4v1.WorkJob, idx int, p *corev1.Pod, at time.Time, retries int) {
	if m.failed[idx] || attemptOf(p) < m.attempts[idx] || m.foldedPod[p.UID] {
		return
	}
	m.foldedPod[p.UID] = true
	did := "retried"
	if m.attempts[idx] > retries {
		did = "failed"
	}
	m.noteCause("output", reasonNoOutput, noOutputTitle(j), idx, p.Spec.NodeName, at, did)
	if m.attempts[idx] > retries {
		m.failed[idx] = true
	}
}

func noOutputTitle(j *c4v1.WorkJob) string {
	var writable []string
	for _, in := range j.Spec.Inputs {
		if !in.ReadOnly {
			writable = append(writable, in.MountPath)
		}
	}
	return fmt.Sprintf("exited 0 having produced nothing: it mounted %s writable and changed, rewrote and reported nothing; "+
		"a job that expects no output mounts its inputs read-only, and a step that rightly changes nothing leaves its summary (.c4/done)",
		strings.Join(writable, ", "))
}
