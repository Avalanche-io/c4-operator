package main

import (
	"context"
	"fmt"

	authnv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// checkManagerIdentity asks the API server who this manager is and refuses
// to start unless it is the identity the admission policies trust for the
// manager's own writes (c4v1.ManagerIdentity). As anyone else, every write
// those policies reserve to the manager would be refused, quietly, at run
// time.
func checkManagerIdentity(ctx context.Context, kube kubernetes.Interface) error {
	// A review that fails, or answers with no user, is not an answer: the
	// manager doesn't start as if it had checked, and doesn't blame the
	// install for what it never learned.
	res, err := kube.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authnv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		return fmt.Errorf("could not learn who the API server says this manager is: %w", err)
	}
	who := res.Status.UserInfo.Username
	if who == "" {
		return fmt.Errorf("could not learn who the API server says this manager is: its answer names no user")
	}
	if who != c4v1.ManagerIdentity {
		return fmt.Errorf("the API server says this manager is %q, and the operator's admission policies (config/policy) trust only %q for the manager's own writes, which would be refused: the operator installs as service account %s in namespace %s",
			who, c4v1.ManagerIdentity, c4v1.ManagerServiceAccount, c4v1.ManagerNamespace)
	}
	return nil
}
