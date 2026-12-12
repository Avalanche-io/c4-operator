package provenance

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
)

// Sign wraps a statement in an envelope signed by a bare key, the form a
// legacy record has (no certificate): the tests' way to make one for
// Verify and VerifyRecord's legacy path. The product signs through
// SignStatement.
func Sign(st *Statement, key ed25519.PrivateKey) ([]byte, error) {
	st.Type, st.PredicateType = StatementType, PredicateType
	payload, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	sig := ed25519.Sign(key, pae(PayloadType, payload))
	env := Envelope{PayloadType: PayloadType, Payload: base64.StdEncoding.EncodeToString(payload),
		Signatures: []Signature{{KeyID: KeyID(key.Public().(ed25519.PublicKey)), Sig: base64.StdEncoding.EncodeToString(sig)}}}
	return json.Marshal(env)
}
