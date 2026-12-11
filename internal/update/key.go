package update

// releaseKey is Portal's release signing public key (base64). It is written
// by `go run ./cmd/portal-release keygen`; the private half lives only in the
// release pipeline's secrets. Empty: this build can't verify updates.
const releaseKey = "2PpCjtsK9dU/FeyWs0TuFz2fH8CeKaH8VY9mYjiHUN8="
