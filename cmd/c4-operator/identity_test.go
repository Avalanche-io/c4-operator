package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	authnv1 "k8s.io/api/authentication/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kfake "k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// The manager asks the API server who it is and starts only as the identity
// its admission policies trust; as anyone else it refuses, saying who it is,
// who the policies trust, and how the operator installs, since its own
// writes would be refused without a word about why.
func TestTheManagerStartsOnlyAsTheIdentityItsPoliciesTrust(t *testing.T) {
	as := func(user string) *kfake.Clientset {
		k := kfake.NewSimpleClientset()
		k.PrependReactor("create", "selfsubjectreviews", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, &authnv1.SelfSubjectReview{Status: authnv1.SelfSubjectReviewStatus{UserInfo: authnv1.UserInfo{Username: user}}}, nil
		})
		return k
	}
	if err := checkManagerIdentity(context.Background(), as(c4v1.ManagerIdentity)); err != nil {
		t.Errorf("as %s: %v", c4v1.ManagerIdentity, err)
	}
	for _, user := range []string{"system:serviceaccount:ops-system:c4-manager", "system:serviceaccount:c4-system:operator", "kubernetes-admin"} {
		err := checkManagerIdentity(context.Background(), as(user))
		if err == nil || !strings.Contains(err.Error(), user) || !strings.Contains(err.Error(), c4v1.ManagerIdentity) || !strings.Contains(err.Error(), "c4-system") {
			t.Errorf("as %s: %v, want a refusal naming who it is and who the policies trust", user, err)
		}
	}
}

// When the review itself fails, or answers with no user, the manager
// doesn't start, and says it couldn't learn who it is, keeping the cause;
// it never blames the install's namespace or account for an answer it
// didn't get.
func TestTheManagerDoesNotStartWhenItCannotLearnWhoItIs(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Group: "authentication.k8s.io", Resource: "selfsubjectreviews"}, "", errors.New("no binding"))
	for name, reply := range map[string]func(ktesting.Action) (bool, runtime.Object, error){
		"forbidden": func(ktesting.Action) (bool, runtime.Object, error) { return true, nil, forbidden },
		"no user": func(ktesting.Action) (bool, runtime.Object, error) {
			return true, &authnv1.SelfSubjectReview{}, nil
		},
	} {
		k := kfake.NewSimpleClientset()
		k.PrependReactor("create", "selfsubjectreviews", reply)
		err := checkManagerIdentity(context.Background(), k)
		if err == nil || !strings.HasPrefix(err.Error(), "could not learn who the API server says this manager is: ") || strings.Contains(err.Error(), "installs as") {
			t.Errorf("%s: %v", name, err)
		}
		if name == "forbidden" && !apierrors.IsForbidden(err) {
			t.Errorf("forbidden: the cause is not kept: %v", err)
		}
	}
}
