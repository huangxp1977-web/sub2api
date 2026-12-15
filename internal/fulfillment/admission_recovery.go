package fulfillment

import (
	"encoding/json"
	"fmt"
	"time"
)

// RecoveryAdmission is private-server journal data, never an HTTP capability.
// Only a trusted local journal reader may restore it. Journal write access is
// equivalent to database write access and must not be granted to clients.
type RecoveryAdmission struct {
	Identity                        Identity
	Key                             int64
	ServerRequest, FinancialRequest string
	EvaluatedAt, Start, End         time.Time
	Card                            int64
	State                           string
}

func MarshalRecoveryAdmission(a *Admission) json.RawMessage {
	if a == nil {
		return json.RawMessage("null")
	}
	b, _ := json.Marshal(RecoveryAdmission{a.identity, a.key, a.serverRequest, a.financialRequest, a.evaluatedAt, a.start, a.end, a.card, a.state})
	return b
}

func RestoreRecoveryAdmission(b json.RawMessage) (*Admission, error) {
	if len(b) == 0 || string(b) == "null" {
		return nil, nil
	}
	var r RecoveryAdmission
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if r.ServerRequest == "" || r.FinancialRequest == "" || r.Key <= 0 {
		return nil, fmt.Errorf("invalid journal admission")
	}
	return &Admission{identity: r.Identity, key: r.Key, serverRequest: r.ServerRequest, financialRequest: r.FinancialRequest, evaluatedAt: r.EvaluatedAt, start: r.Start, end: r.End, card: r.Card, state: r.State}, nil
}
