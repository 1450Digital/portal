package update

// releaseKey is Portal's release signing public key (base64). It is written
// by `go run ./cmd/portal-release keygen`; the private half lives only in the
// release pipeline's secrets. Empty: this build can't verify updates.
const releaseKey = "vgm4VRoV5OUaDK7rpcWD85zEvaXZfYFbw9cqVAkcIPs="
