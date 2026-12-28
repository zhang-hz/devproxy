package ghcdn

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

const (
	RepoRoutePrefix    = "gh/repo/"
	ReleaseRoutePrefix = "gh/rel/"
	MaxLength          = 8192
)

var (
	ErrTooLong   = errors.New("github path too long")
	ErrInvalid   = errors.New("invalid github path")
	ErrNotFound  = errors.New("github repository or version not found")
	ErrUpstream  = errors.New("github metadata upstream error")
	ErrRateLimit = errors.New("github metadata rate limited")
)

var (
	ownerRE   = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)
	repoRE    = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
	versionRE = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._+-]{0,127}$`)
)

// Request is a parsed GitHub repository file request:
// gh/repo/<owner>/<repo>[@<version>]/<file>.
type Request struct {
	Owner   string
	Repo    string
	Version string // empty means latest
	File    string // escaped path relative to repository root
}

// ReleaseRequest is a parsed GitHub Release asset request:
// gh/rel/<owner>/<repo>[@<tag|latest>]/<asset>.
type ReleaseRequest struct {
	Owner   string
	Repo    string
	Version string // empty or "latest" means latest release
	Asset   string // escaped asset path
}

func Parse(rest, rawQuery string) (*Request, error) {
	owner, repo, version, file, err := parseCommon(rest, rawQuery, RepoRoutePrefix)
	if err != nil {
		return nil, err
	}
	return &Request{Owner: owner, Repo: repo, Version: version, File: file}, nil
}

func ParseRelease(rest, rawQuery string) (*ReleaseRequest, error) {
	owner, repo, version, asset, err := parseCommon(rest, rawQuery, ReleaseRoutePrefix)
	if err != nil {
		return nil, err
	}
	return &ReleaseRequest{Owner: owner, Repo: repo, Version: version, Asset: asset}, nil
}

func parseCommon(rest, rawQuery, prefix string) (owner, repo, version, file string, err error) {
	if len(rest)+len(rawQuery) > MaxLength {
		return "", "", "", "", fmt.Errorf("%w: length exceeds %d", ErrTooLong, MaxLength)
	}
	if !strings.HasPrefix(rest, prefix) {
		return "", "", "", "", fmt.Errorf("%w: expected %s prefix", ErrInvalid, prefix)
	}
	trimmed := strings.TrimPrefix(rest, prefix)
	if trimmed == "" {
		return "", "", "", "", fmt.Errorf("%w: empty repository", ErrInvalid)
	}
	parts := strings.Split(trimmed, "/")
	if len(parts) < 3 {
		return "", "", "", "", fmt.Errorf("%w: expected owner/repo/file", ErrInvalid)
	}
	owner, err = url.PathUnescape(parts[0])
	if err != nil || !ownerRE.MatchString(owner) {
		return "", "", "", "", fmt.Errorf("%w: invalid owner", ErrInvalid)
	}
	repoPart, err := url.PathUnescape(parts[1])
	if err != nil {
		return "", "", "", "", fmt.Errorf("%w: invalid repository escape", ErrInvalid)
	}
	repo, version, hasVersion := strings.Cut(repoPart, "@")
	if !repoRE.MatchString(repo) || repo == "." || repo == ".." {
		return "", "", "", "", fmt.Errorf("%w: invalid repository", ErrInvalid)
	}
	if hasVersion {
		if version == "" {
			return "", "", "", "", fmt.Errorf("%w: empty version", ErrInvalid)
		}
		if !versionRE.MatchString(version) {
			return "", "", "", "", fmt.Errorf("%w: invalid version", ErrInvalid)
		}
	}
	file = strings.Join(parts[2:], "/")
	if err := validateFile(parts[2:]); err != nil {
		return "", "", "", "", err
	}
	return owner, repo, version, file, nil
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

// RawURL builds the fixed raw.githubusercontent.com repository file URL.
func (r *Request) RawURL(ref string) string {
	return "https://raw.githubusercontent.com/" +
		url.PathEscape(r.Owner) + "/" +
		url.PathEscape(r.Repo) + "/" +
		url.PathEscape(ref) + "/" +
		r.File
}

// ReleaseURL builds the fixed github.com Release asset URL. "latest" (or the
// empty version) lets GitHub resolve the latest published release; an explicit
// version is used as the release tag.
func (r *ReleaseRequest) ReleaseURL() string {
	base := "https://github.com/" +
		url.PathEscape(r.Owner) + "/" +
		url.PathEscape(r.Repo) + "/releases/"
	if r.Version == "" || r.Version == "latest" {
		base += "latest/download/"
	} else {
		base += "download/" + url.PathEscape(r.Version) + "/"
	}
	return base + r.Asset
}
