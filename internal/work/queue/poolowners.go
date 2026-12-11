package queue

import (
	"fmt"
	"slices"
	"strings"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// servingPools keeps those of names whose pool runs j's owner's work
// (Pool spec.owners; a pool with none runs anyone's) and, for a job with a
// writable input, can capture what its units write: a host pool (people's
// own machines, run by c4-agent, which reads no volumes) captures nothing.
// When none serves, why says so, for the job's Schedulable condition (and a
// dry run refuses the job).
func (q *Queue) servingPools(j *c4v1.WorkJob, names []string) ([]string, string) {
	q.derivMu.Lock()
	defer q.derivMu.Unlock()
	owner := j.Annotations[c4v1.AnnotationOwner]
	writable := ""
	for _, in := range j.Spec.Inputs {
		if !in.ReadOnly {
			writable = in.MountPath
			break
		}
	}
	var kept, refused []string
	byOwner := false
	for _, n := range names {
		if writable != "" && q.hostPools[n] {
			refused = append(refused, fmt.Sprintf("pool %s runs on people's own machines, where nothing captures what a unit writes, and input %s is writable: give the job a pool whose nodes run the node daemon, or mark the input readOnly", n, writable))
			continue
		}
		o := q.poolOwners[n]
		if len(o) == 0 || owner != "" && slices.Contains(o, owner) {
			kept = append(kept, n)
			continue
		}
		refused = append(refused, fmt.Sprintf("pool %s runs only the jobs of %s", n, strings.Join(o, ", ")))
		byOwner = true
	}
	if len(kept) > 0 || len(refused) == 0 {
		return kept, ""
	}
	if !byOwner {
		return nil, strings.Join(refused, "; ")
	}
	whose := "this job has no owner"
	if owner != "" {
		whose = "this job is " + owner + "'s"
	}
	return nil, strings.Join(refused, "; ") + "; " + whose
}
