package identity

import "crypto/sha256"

// Digest lets session-bound services discard state without receiving a session credential.
func (binding SessionBinding) Digest() [sha256.Size]byte {
	return binding.digest
}
