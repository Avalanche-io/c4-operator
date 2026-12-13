package storeurl

// S3 credentials and their sources (Credentials, CredentialSource, Static,
// Ambient) are declared in awscreds.go.

// keyed reports whether c holds keys to sign with.
func keyed(c Credentials) bool { return c.AccessKeyID != "" && c.SecretAccessKey != "" }
