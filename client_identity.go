package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
)

const (
	legacyClientID          = "legacy"
	operatorClientID        = "operator"
	clientVerifierFileLimit = 64 << 10
	maxClientVerifiers      = 128
)

type clientConfigEntry struct {
	ID          string `json:"id"`
	TokenSHA256 string `json:"token_sha256"`
}

type clientConfigDocument struct {
	Clients []clientConfigEntry `json:"clients"`
}

type clientVerifier struct {
	id     string
	digest [sha256.Size]byte
}

var clientIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)

// The configured file holds only verifier digests. Read the bounded file on
// each named-client request so removing one mapping revokes subsequent calls
// without restarting the server. Invalid updates fail closed for named keys.
func readClientVerifiers(path string) ([]clientVerifier, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("client verifier file is not a regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, clientVerifierFileLimit+1))
	if err != nil || len(raw) > clientVerifierFileLimit {
		return nil, errors.New("cannot read client verifier file within size limit")
	}

	var config clientConfigDocument
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&config); err != nil {
		return nil, errors.New("invalid client verifier document")
	}
	if decoder.Decode(new(any)) != io.EOF || len(config.Clients) > maxClientVerifiers {
		return nil, errors.New("invalid client verifier document")
	}

	ids := make(map[string]bool, len(config.Clients))
	digests := make(map[[sha256.Size]byte]bool, len(config.Clients))
	verifiers := make([]clientVerifier, 0, len(config.Clients))
	for _, entry := range config.Clients {
		if !clientIDPattern.MatchString(entry.ID) || entry.ID == legacyClientID ||
			entry.ID == operatorClientID || ids[entry.ID] {
			return nil, errors.New("invalid or duplicate client ID")
		}
		var verifier clientVerifier
		if len(entry.TokenSHA256) != hex.EncodedLen(len(verifier.digest)) {
			return nil, errors.New("invalid client token digest")
		}
		if _, err := hex.Decode(verifier.digest[:], []byte(entry.TokenSHA256)); err != nil {
			return nil, errors.New("invalid client token digest")
		}
		if digests[verifier.digest] {
			return nil, errors.New("duplicate client token digest")
		}
		ids[entry.ID] = true
		digests[verifier.digest] = true
		verifier.id = entry.ID
		verifiers = append(verifiers, verifier)
	}
	return verifiers, nil
}

func (s *server) authenticateMCP(token string) (string, bool) {
	key := s.currentKey()
	if key != "" && subtle.ConstantTimeCompare([]byte(token), []byte(key)) == 1 {
		return legacyClientID, true
	}

	// Named tokens are canonical, unpadded base64url encodings of 32 bytes.
	// The configured hash covers the text in the URL, not the decoded bytes.
	if s.clientsPath == "" || len(token) != base64.RawURLEncoding.EncodedLen(32) ||
		strings.ContainsAny(token, "\r\n") {
		return "", false
	}
	if decoded, err := base64.RawURLEncoding.Strict().DecodeString(token); err != nil || len(decoded) != 32 {
		return "", false
	}
	verifiers, err := readClientVerifiers(s.clientsPath)
	if err != nil {
		return "", false
	}

	digest := sha256.Sum256([]byte(token))
	id := ""
	for _, verifier := range verifiers {
		if subtle.ConstantTimeCompare(digest[:], verifier.digest[:]) == 1 {
			id = verifier.id
		}
	}
	return id, id != ""
}

// authenticateMCPBearer authenticates OAuth 2.1 Bearer tokens presented on /mcp.
// Kept separate from authenticateMCP so OAuth bearer tokens are never accepted
// in URL paths (/mcp/<token>) and legacy URL keys are not accepted as Bearer.
func (s *server) authenticateMCPBearer(token string) (string, bool) {
	if clientID, ok := s.oauthAuthenticateBearer(token); ok {
		return oauthClientIdentifier(clientID), true
	}
	return "", false
}

// oauthClientIdentifier maps an OAuth client_id onto a stable ClientID used by
// job ownership and audit records. The client_id is arbitrary (base64url), so
// it is hashed and hex-encoded: a fixed-size lowercase identifier that fits
// the ^[a-z][a-z0-9_-]{0,47}$ rule for named client IDs and never collides
// with the reserved legacy/operator IDs.
func oauthClientIdentifier(clientID string) string {
	sum := sha256.Sum256([]byte(clientID))
	return "oauth_" + hex.EncodeToString(sum[:16])
}

type clientContextKey struct{}

func withClient(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, clientContextKey{}, id)
}

func clientFromContext(ctx context.Context) string {
	if id, ok := ctx.Value(clientContextKey{}).(string); ok {
		return id
	}
	// Direct calls by legacy in-process helpers have no HTTP context.
	// Authenticated HTTP requests always set a client before dispatch.
	return legacyClientID
}
