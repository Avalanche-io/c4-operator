package v1alpha1

// The manager's identity: the service account the operator installs as
// (config/manager, config/rbac) and the one account its admission policies
// trust for its own writes (config/policy). The manager asks the API server
// who it is and refuses to start as anyone else (cmd/c4-operator), and a
// test holds every manifest to this one statement, so they can't disagree.
const (
	ManagerNamespace      = "c4-system"
	ManagerServiceAccount = "c4-manager"
	ManagerIdentity       = "system:serviceaccount:" + ManagerNamespace + ":" + ManagerServiceAccount
)
