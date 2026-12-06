package ghcr

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	ErrNotFound = errors.New("registry path not found")
	ErrInvalid  = errors.New("invalid registry path")
	ErrTooLong  = errors.New("registry path too long")
)

const MaxPathLength = 8192

var (
	repositoryRE = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	tagRE        = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
	digestRE     = regexp.MustCompile(`^[a-z0-9]+(?:[.+_-][a-z0-9]+)*:[a-fA-F0-9]+$`)
)

type Operation string

const (
	OpManifest  Operation = "manifests"
	OpBlob      Operation = "blobs"
	OpTags      Operation = "tags"
	OpReferrers Operation = "referrers"
)

type Request struct {
	Token             string
	Repository        string
	RepositoryEscaped string
	Operation         Operation
	Reference         string
	RawQuery          string
	UpstreamPath      string
}

func ParsePath(path, rawQuery string) (*Request, error) {
	if len(path)+len(rawQuery) > MaxPathLength {
		return nil, fmt.Errorf("%w: length exceeds %d", ErrTooLong, MaxPathLength)
	}
	if !strings.HasPrefix(path, "/v2/") {
		return nil, ErrNotFound
	}
	trimmed := strings.TrimPrefix(path, "/v2/")
	if trimmed == "" {
		return nil, ErrNotFound
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 4 {
		return nil, ErrNotFound
	}
	token := parts[0]
	if token == "" {
		return nil, ErrNotFound
	}
	n := len(parts)
	for _, p := range parts[1:] {
		decoded, err := url.PathUnescape(p)
		if err != nil || decoded == "." || decoded == ".." || hasBadDecoded(decoded) {
			return nil, fmt.Errorf("%w: invalid path segment", ErrInvalid)
		}
	}
	opName := parts[n-2]
	ref := parts[n-1]
	var op Operation
	switch opName {
	case "manifests":
		op = OpManifest
	case "blobs":
		op = OpBlob
	case "tags":
		if ref != "list" {
			return nil, ErrNotFound
		}
		op = OpTags
		ref = "list"
	case "referrers":
		op = OpReferrers
	default:
		return nil, ErrNotFound
	}
	if ref == "" || (op == OpBlob && ref == "uploads") {
		return nil, ErrNotFound
	}
	repoParts := parts[1 : n-2]
	if len(repoParts) == 0 {
		return nil, ErrNotFound
	}
	for _, p := range repoParts {
		if p == "" {
			return nil, fmt.Errorf("%w: empty repository segment", ErrInvalid)
		}
	}
	repoEsc := strings.Join(repoParts, "/")
	repo, err := decodeRegistryPath(repoEsc)
	if err != nil {
		return nil, err
	}
	if len(repo) > 255 || !repositoryRE.MatchString(repo) {
		return nil, fmt.Errorf("%w: invalid repository", ErrInvalid)
	}
	decodedRef, err := decodeRegistryPath(ref)
	if err != nil {
		return nil, err
	}
	if !validReference(op, decodedRef) {
		return nil, fmt.Errorf("%w: invalid reference", ErrInvalid)
	}
	if hasBadRaw(strings.Join(parts, "/")) || hasBadRaw(rawQuery) {
		return nil, fmt.Errorf("%w: control character", ErrInvalid)
	}

	var upstream string
	switch op {
	case OpManifest:
		upstream = "/v2/" + repoEsc + "/manifests/" + ref
	case OpBlob:
		upstream = "/v2/" + repoEsc + "/blobs/" + ref
	case OpTags:
		upstream = "/v2/" + repoEsc + "/tags/list"
	case OpReferrers:
		upstream = "/v2/" + repoEsc + "/referrers/" + ref
	}
	return &Request{
		Token:             token,
		Repository:        repo,
		RepositoryEscaped: repoEsc,
		Operation:         op,
		Reference:         ref,
		RawQuery:          rawQuery,
		UpstreamPath:      upstream,
	}, nil
}

func decodeRegistryPath(s string) (string, error) {
	decoded, err := url.PathUnescape(s)
	if err != nil {
		return "", fmt.Errorf("%w: path escape: %v", ErrInvalid, err)
	}
	if decoded == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalid)
	}
	if !utf8.ValidString(decoded) || hasBadDecoded(decoded) {
		return "", fmt.Errorf("%w: control character or backslash", ErrInvalid)
	}
	for _, seg := range strings.Split(decoded, "/") {
		if seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: dot segment", ErrInvalid)
		}
	}
	return decoded, nil
}

func validReference(op Operation, ref string) bool {
	switch op {
	case OpManifest:
		return tagRE.MatchString(ref) || digestRE.MatchString(ref)
	case OpBlob, OpReferrers:
		return digestRE.MatchString(ref)
	case OpTags:
		return ref == "list"
	default:
		return false
	}
}

func hasBadRaw(s string) bool {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\\' || b == 0 || b < 0x20 || b == 0x7f {
			return true
		}
	}
	return false
}

func hasBadDecoded(s string) bool {
	for _, r := range s {
		if r == '\\' || r == 0 || r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
