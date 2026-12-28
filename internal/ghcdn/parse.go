package ghcdn

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const MaxLength = 8192

var (
	ErrTooLong   = errors.New("gh path too long")
	ErrInvalid   = errors.New("invalid gh path")
	ErrNotFound  = errors.New("github repository or version not found")
	ErrUpstream  = errors.New("github metadata upstream error")
	ErrRateLimit = errors.New("github metadata rate limited")
)

var (
	ownerRE   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoRE    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	versionRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]{0,127}$`)
)

// Request is a parsed jsDelivr-style GitHub file request:
// gh/<owner>/<repo>[@<version>]/<file>.
type Request struct {
	Owner   string
	Repo    string
	Version string // empty means latest
	File    string // escaped path relative to repository root
}

func Parse(rest, rawQuery string) (*Request, error) {
	if len(rest)+len(rawQuery) > MaxLength {
		return nil, fmt.Errorf("%w: length exceeds %d", ErrTooLong, MaxLength)
	}
	const prefix = "gh/"
	if !strings.HasPrefix(rest, prefix) {
		return nil, fmt.Errorf("%w: expected gh/ prefix", ErrInvalid)
	}
	trimmed := strings.TrimPrefix(rest, prefix)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty repository", ErrInvalid)
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 3 {
		return nil, fmt.Errorf("%w: expected owner/repo/file", ErrInvalid)
	}
	owner, err := url.PathUnescape(parts[0])
	if err != nil || !ownerRE.MatchString(owner) {
		return nil, fmt.Errorf("%w: invalid owner", ErrInvalid)
	}
	repoPart, err := url.PathUnescape(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid repository escape", ErrInvalid)
	}
	repo, version, hasVersion := strings.Cut(repoPart, "@")
	if !repoRE.MatchString(repo) || repo == "." || repo == ".." {
		return nil, fmt.Errorf("%w: invalid repository", ErrInvalid)
	}
	if hasVersion {
		if version == "" {
			return nil, fmt.Errorf("%w: empty version", ErrInvalid)
		}
		if !versionRE.MatchString(version) {
			return nil, fmt.Errorf("%w: invalid version", ErrInvalid)
		}
	}
	file := strings.Join(parts[2:], "/")
	if err := validateFile(parts[2:]); err != nil {
		return nil, err
	}
	return &Request{Owner: owner, Repo: repo, Version: version, File: file}, nil
}

func validateFile(parts []string) error {
	if len(parts) == 0 {
		return fmt.Errorf("%w: empty file", ErrInvalid)
	}
	for _, part := range parts {
		decoded, err := url.PathUnescape(part)
		if err != nil {
			return fmt.Errorf("%w: invalid file escape", ErrInvalid)
		}
		if decoded == "" || decoded == "." || decoded == ".." {
			return fmt.Errorf("%w: invalid file segment", ErrInvalid)
		}
		for _, r := range decoded {
			if r == '\\' || r == 0 || r < 0x20 || r == 0x7f {
				return fmt.Errorf("%w: invalid file character", ErrInvalid)
			}
		}
	}
	return nil
}

// RawURL builds the fixed raw.githubusercontent.com file URL. The caller must
// pass the resolved version ref; exact selectors are validated by Parse and
// resolved refs come from semver tags or a validated HEAD SHA.
func (r *Request) RawURL(ref string) string {
	return "https://raw.githubusercontent.com/" +
		url.PathEscape(r.Owner) + "/" +
		url.PathEscape(r.Repo) + "/" +
		url.PathEscape(ref) + "/" +
		r.File
}
