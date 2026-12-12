package node

import (
	"context"
	"encoding/json"
	"errors"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// AnnotatePod sets annotations on the pod ns/name if it is still the pod
// with uid, in one merge patch that carries the uid. The API server checks
// the uid as it writes, so there is no read before the write and no window
// in which a pod that took the name since could be written to. gone is
// true when there is no such pod: NotFound, or another pod holds the name
// (the server refuses the patch). An empty uid writes to whatever pod has
// the name.
func AnnotatePod(ctx context.Context, c client.Client, ns, name, uid string, ann map[string]string) (gone bool, err error) {
	meta := map[string]any{"annotations": ann}
	if uid != "" {
		meta["uid"] = uid
	}
	patch, err := json.Marshal(map[string]any{"metadata": meta})
	if err != nil {
		return false, err
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}}
	err = c.Patch(ctx, pod, client.RawPatch(types.MergePatchType, patch))
	if apierrors.IsNotFound(err) || uidRefused(err) {
		return true, nil
	}
	return false, err
}

// uidRefused reports whether err is the API server refusing a patch whose
// metadata.uid is not the object's: 422 Invalid, its cause on the field
// metadata.uid ("field is immutable"), as measured on the API server
// (TestAnnotatePodNamesThePodItMeans, internal/work/queue).
func uidRefused(err error) bool {
	if !apierrors.IsInvalid(err) {
		return false
	}
	var st apierrors.APIStatus
	if !errors.As(err, &st) || st.Status().Details == nil {
		return false
	}
	for _, c := range st.Status().Details.Causes {
		if c.Field == "metadata.uid" {
			return true
		}
	}
	return false
}
