package agent

import (
	"errors"
	"strings"

	"charm.land/fantasy/v2"
)

// isContextOverflow reports a provider rejection because the request exceeds
// the model's context window. Fantasy flags the formats it parses; the message
// check covers providers that word it differently, such as MiniMax's
// "context window exceeds limit".
func isContextOverflow(err error) bool {
	var fe *fantasy.Error
	if !errors.As(err, &fe) {
		return false
	}
	return fe.Kind == fantasy.ErrContextOverflow ||
		strings.Contains(strings.ToLower(fe.Message), "context window exceeds")
}
