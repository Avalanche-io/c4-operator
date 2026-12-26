package queue

import (
	"time"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
	"github.com/Avalanche-io/c4-operator/work/sched"
)

// The policy's state (sched.State) lives in the leader's memory. A new
// leader rebuilds it, on its first tick and before its first decision,
// from what is recorded (DESIGN 10.19): the jobs' decision records
// (status.decisions, the newest 16 of each job after a restart) and the
// unit pods themselves.
//
//   - pending, the soft stops asked and not yet carried out, and the
//     queue's own yieldAsked: from each running pod's yield and yield-by
//     annotations, with the job it was for from the unit's newest yield
//     decision. A deadline already past is stopped on that first tick.
//   - took (no take-back between two jobs within the hour) and guardHit
//     (no guard start for StarvationDeferMax after a guard unit was
//     preempted): from the decisions.
//   - preemptLog (the per-pool rate limit): from the decisions' times, in
//     the job's one pool, or in every pool the job may use when nothing
//     recorded says which: after a restart the limit can be tighter than
//     it should be for one window, never looser.
//   - guard (units the starvation guard started): from the pods'
//     dispatch-tier annotation, set at release.
//
// Left lost: surplus (a burst pool's idle clock restarts, which only
// delays a release). The Manual baseline's state is not in the document:
// Manual is the simulator's baseline, which the manager can't select.
func (q *Queue) stateFromRecords(views []*view) sched.StateDoc {
	var d sched.StateDoc
	took := map[[2]string]time.Time{}
	guardHit := map[string]time.Time{}
	preemptLog := map[string][]time.Time{}
	later := func(m map[string]time.Time, k string, at time.Time) {
		if at.After(m[k]) {
			m[k] = at
		}
	}
	for _, v := range views {
		m := v.mem
		yieldFor := map[int]string{} // each unit's newest yield decision's job
		for _, dr := range m.decisions {
			if dr.Kind != "stop" && dr.Kind != "yield" || dr.Reason == reasonYieldDeadline {
				// The stop at a yield deadline carries out a request
				// already recorded: not another preemption.
				continue
			}
			r := sched.PreemptReason(dr.Reason)
			if dr.Kind == "yield" {
				yieldFor[dr.Unit] = dr.For
			}
			if dr.For != "" {
				k := [2]string{v.key, dr.For}
				if dr.At.After(took[k]) {
					took[k] = dr.At
				}
			}
			if r == sched.ReasonGuard {
				later(guardHit, v.key, dr.At)
			}
			if r != sched.ReasonCapacity {
				for _, p := range v.pools {
					preemptLog[p] = append(preemptLog[p], dr.At)
				}
			}
		}
		for idx, p := range v.pods {
			r, ok := v.running[idx]
			if !ok || p.DeletionTimestamp != nil {
				continue
			}
			id := unitID(v.key, idx)
			if p.Annotations[c4v1.AnnotationDispatchTier] == string(sched.TierStarvation) {
				d.Guard = append(d.Guard, sched.NamedTimeDoc{Name: id, At: r.started})
			}
			reason := p.Annotations[c4v1.AnnotationYield]
			by, err := time.Parse(time.RFC3339, p.Annotations[c4v1.AnnotationYieldBy])
			if reason == "" || err != nil {
				continue
			}
			asked := by.Add(-yieldGrace)
			if _, ok := m.yieldAsked[idx]; !ok {
				m.yieldAsked[idx] = asked
			}
			d.Pending = append(d.Pending, sched.PendingDoc{Unit: id, Job: v.key, For: yieldFor[idx], Pool: r.pool,
				Slots: r.slots, At: asked, Reason: sched.PreemptReason(reason)})
		}
	}
	for k, at := range took {
		d.Took = append(d.Took, sched.TookDoc{Victim: k[0], For: k[1], At: at})
	}
	for j, at := range guardHit {
		d.GuardHit = append(d.GuardHit, sched.NamedTimeDoc{Name: j, At: at})
	}
	for p, ts := range preemptLog {
		d.PreemptLog = append(d.PreemptLog, sched.PoolTimesDoc{Pool: p, Times: ts})
	}
	return d
}
