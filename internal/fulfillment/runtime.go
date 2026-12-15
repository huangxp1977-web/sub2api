package fulfillment

import (
	"encoding/hex"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Runtime is deployment input, not inferred build provenance. The publisher must
// register the matching run explicitly before enabling any scope.
type Runtime struct{ RunID, BinarySHA, ContractSHA string }

func digest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && strings.ToLower(s) == s
}

// RuntimeFor leaves unlisted scopes on the schema-independent legacy path.
// Invalid enabled configuration fails closed, rather than silently billing alone.
func Enabled() bool { return os.Getenv("FULFILLMENT_DB328_ENABLED") == "1" }

// ScopesForUser parses the entire list, so malformed configuration is explicit,
// but membership discovery does not require managed build provenance or legacy rows.
func ScopesForUser(userID int64) ([]Identity, error) {
	if !Enabled() {
		return nil, nil
	}
	var result []Identity
	for _, scope := range strings.Split(os.Getenv("FULFILLMENT_DB328_SCOPES"), ",") {
		parts := strings.Split(scope, ":")
		if len(parts) != 3 {
			return nil, fmt.Errorf("invalid fulfillment scope: expected user:subscription:group")
		}
		values := [3]int64{}
		for i, p := range parts {
			n, err := strconv.ParseInt(p, 10, 64)
			if err != nil || n <= 0 {
				return nil, ErrInvalid
			}
			values[i] = n
		}
		id := Identity{values[0], values[1], values[2]}
		if id.UserID == userID {
			result = append(result, id)
		}
	}
	return result, nil
}

func RuntimeFor(id Identity) (*Runtime, error) {
	scopes, err := ScopesForUser(id.UserID)
	if err != nil {
		return nil, err
	}
	matched := false
	for _, scope := range scopes {
		if scope == id {
			matched = true
		}
	}
	if !matched {
		return nil, nil
	}
	binary, contract := os.Getenv("FULFILLMENT_BINARY_SHA256"), os.Getenv("FULFILLMENT_CONTRACT_SHA256")
	if !digest(binary) || !digest(contract) {
		return nil, fmt.Errorf("fulfillment requires full binary and contract SHA256")
	}
	return &Runtime{RunID: "runtime:db328-r1:" + binary, BinarySHA: binary, ContractSHA: contract}, nil
}
