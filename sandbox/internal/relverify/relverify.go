// Package relverify downloads and verifies signed Groundcrew releases with
// Sigstore cosign. Signing identity values are pinned here and never read from
// release.env, the website, or tags.
package relverify

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// Pinned release signing identity (never read from external inputs).
	ExpectedRepo       = "can-can/groundcrew"
	ExpectedRepoID     = "1515771191"
	ExpectedIdentity   = "https://github.com/can-can/groundcrew/.github/workflows/release.yml@refs/heads/main"
	ExpectedIssuer     = "https://token.actions.githubusercontent.com"
	DefaultReleasesAPI = "https://api.github.com/repos/can-can/groundcrew/releases?per_page=30"
	DefaultImagePrefix = "ghcr.io/can-can/groundcrew@sha256:"

	// cosign 3 stores the TUF trusted root under the repository host folder.
	TrustedRootSubpath = ".sigstore/root/tuf-repo-cdn.sigstore.dev/targets/trusted_root.json"

	OIDCommitSHA = "1.3.6.1.4.1.57264.1.13"
	OIDRepoID    = "1.3.6.1.4.1.57264.1.15"
)

// Exit codes returned by cmd/gc-verify so shell callers distinguish signature
// refusals from temporary network/TUF errors and human-decision gates.
const (
	ExitOK         = 0
	ExitRefused    = 10
	ExitDowngrade  = 11
	ExitNeedsHuman = 12
	ExitTemp       = 13
)

var (
	ErrRefused    = errors.New("signature refused")
	ErrDowngrade  = errors.New("version is not newer")
	ErrNeedsHuman = errors.New("requires owner decision")
	ErrTemp       = errors.New("temporary check failure")

	semverRe = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`)
	imageRe  = regexp.MustCompile(`^[A-Za-z0-9./:_-]+@sha256:[0-9a-f]{64}$`)
)

// Release holds parsed fields of a verified release.env file.
type Release struct {
	Version     string
	SetupImage  string
	Note        string
	Fixed       string
	ManualBelow string
	DecideNote  string
	HasUnknown  bool
	UnknownKeys []string
	CommitSHA   string
}

// FormatEnv emits the normalized release.env lines for known keys.
func (r Release) FormatEnv() string {
	var b strings.Builder
	fmt.Fprintf(&b, "GC_VERSION=%s\n", r.Version)
	fmt.Fprintf(&b, "GC_SETUP_IMAGE=%s\n", r.SetupImage)
	if r.Note != "" {
		fmt.Fprintf(&b, "GC_NOTE=%s\n", sanitizeLine(r.Note, 160))
	}
	if r.Fixed != "" {
		fmt.Fprintf(&b, "GC_FIXED=%s\n", r.Fixed)
	}
	if r.ManualBelow != "" {
		fmt.Fprintf(&b, "GC_MANUAL_BELOW=%s\n", r.ManualBelow)
	}
	if r.DecideNote != "" {
		fmt.Fprintf(&b, "GC_DECIDE_NOTE=%s\n", sanitizeLine(r.DecideNote, 160))
	}
	return b.String()
}

// ValidSemver reports whether s is a strict MAJOR.MINOR.PATCH version.
func ValidSemver(s string) bool {
	return semverRe.MatchString(s)
}

// CompareSemver compares two strict semver strings (-1, 0, +1).
func CompareSemver(a, b string) (int, bool) {
	if !ValidSemver(a) || !ValidSemver(b) {
		return 0, false
	}
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	for i := range 3 {
		va, _ := strconv.Atoi(pa[i])
		vb, _ := strconv.Atoi(pb[i])
		if va != vb {
			if va < vb {
				return -1, true
			}
			return 1, true
		}
	}
	return 0, true
}

// HigherSemver reports whether a > b as strict semver versions.
func HigherSemver(a, b string) bool {
	cmp, ok := CompareSemver(a, b)
	return ok && cmp > 0
}

// ParseReleaseEnv parses release.env and records unknown keys before discarding
// any lines, so automatic updates refuse unrecognized fields.
func ParseReleaseEnv(body, requiredImagePrefix string) (Release, error) {
	var r Release
	seen := map[string]bool{}
	for _, raw := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || k == "" {
			r.HasUnknown = true
			r.UnknownKeys = append(r.UnknownKeys, line)
			continue
		}
		if seen[k] {
			return Release{}, fmt.Errorf("%w: duplicate key %s in release.env", ErrRefused, k)
		}
		seen[k] = true
		switch k {
		case "GC_VERSION":
			r.Version = strings.TrimSpace(v)
		case "GC_SETUP_IMAGE":
			r.SetupImage = strings.TrimSpace(v)
		case "GC_NOTE":
			r.Note = sanitizeLine(v, 160)
		case "GC_FIXED":
			r.Fixed = strings.TrimSpace(v)
		case "GC_MANUAL_BELOW":
			r.ManualBelow = strings.TrimSpace(v)
		case "GC_DECIDE_NOTE":
			r.DecideNote = sanitizeLine(v, 160)
		default:
			r.HasUnknown = true
			r.UnknownKeys = append(r.UnknownKeys, k)
		}
	}
	if !ValidSemver(r.Version) {
		return Release{}, fmt.Errorf("%w: invalid GC_VERSION in release.env", ErrRefused)
	}
	if !imageRe.MatchString(r.SetupImage) {
		return Release{}, fmt.Errorf("%w: invalid GC_SETUP_IMAGE in release.env", ErrRefused)
	}
	if requiredImagePrefix != "" && !strings.HasPrefix(r.SetupImage, requiredImagePrefix) {
		return Release{}, fmt.Errorf("%w: GC_SETUP_IMAGE must start with %s", ErrRefused, requiredImagePrefix)
	}
	if r.Fixed != "" && !ValidSemver(r.Fixed) {
		return Release{}, fmt.Errorf("%w: invalid GC_FIXED in release.env", ErrRefused)
	}
	if r.ManualBelow != "" && !ValidSemver(r.ManualBelow) {
		return Release{}, fmt.Errorf("%w: invalid GC_MANUAL_BELOW in release.env", ErrRefused)
	}
	return r, nil
}

type sigstoreBundle struct {
	VerificationMaterial struct {
		Certificate struct {
			RawBytes string `json:"rawBytes"`
		} `json:"certificate"`
		X509CertificateChain struct {
			Certificates []struct {
				RawBytes string `json:"rawBytes"`
			} `json:"certificates"`
		} `json:"x509CertificateChain"`
	} `json:"verificationMaterial"`
}

// ExtractFulcioOIDs parses the Fulcio X.509 certificate inside a Sigstore bundle
// and returns all Fulcio extensions (1.3.6.1.4.1.57264.1.*).
func ExtractFulcioOIDs(bundleJSON []byte) (map[string]string, error) {
	var b sigstoreBundle
	if err := json.Unmarshal(bundleJSON, &b); err != nil {
		return nil, fmt.Errorf("%w: invalid signature bundle JSON: %v", ErrRefused, err)
	}
	rawB64 := b.VerificationMaterial.Certificate.RawBytes
	if rawB64 == "" && len(b.VerificationMaterial.X509CertificateChain.Certificates) > 0 {
		rawB64 = b.VerificationMaterial.X509CertificateChain.Certificates[0].RawBytes
	}
	if rawB64 == "" {
		return nil, fmt.Errorf("%w: signature bundle has no certificate", ErrRefused)
	}
	der, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid certificate base64: %v", ErrRefused, err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid X.509 certificate: %v", ErrRefused, err)
	}
	out := map[string]string{}
	for _, ext := range cert.Extensions {
		id := ext.Id.String()
		if !strings.HasPrefix(id, "1.3.6.1.4.1.57264.1.") {
			continue
		}
		var s string
		if rest, err := asn1.Unmarshal(ext.Value, &s); err == nil && len(rest) == 0 {
			out[id] = s
		} else {
			out[id] = string(ext.Value)
		}
	}
	return out, nil
}

// VerifyFunc runs cosign verify-blob (swappable in unit tests).
type VerifyFunc func(ctx context.Context, envPath, bundlePath, trustedRoot, issuer, identity string) error

// InitFunc runs cosign initialize to refresh trusted_root.json (swappable in unit tests).
type InitFunc func(ctx context.Context, trustedRoot string) error

// Options controls Resolve.
type Options struct {
	CurrentVersion      string
	Auto                bool
	SkipFile            string
	ReleasesAPIURL      string // default DefaultReleasesAPI
	ReleaseURL          string // optional direct release.env URL (also fetches .bundle)
	RequiredImagePrefix string // default DefaultImagePrefix when empty and ReleaseURL == ""
	CosignBin           string // default "cosign"
	TrustedRoot         string // default $HOME/TrustedRootSubpath
	ExpectedIdentity    string // default ExpectedIdentity
	ExpectedIssuer      string // default ExpectedIssuer
	ExpectedRepoID      string // default ExpectedRepoID
	Client              *http.Client
	VerifyFn            VerifyFunc
	InitFn              InitFunc
}

func (o *Options) defaults() {
	if o.ReleasesAPIURL == "" {
		o.ReleasesAPIURL = DefaultReleasesAPI
	}
	if o.RequiredImagePrefix == "" && o.ReleaseURL == "" {
		o.RequiredImagePrefix = DefaultImagePrefix
	}
	if o.CosignBin == "" {
		o.CosignBin = "cosign"
	}
	customTrustedRoot := o.TrustedRoot != ""
	if o.TrustedRoot == "" {
		home, _ := os.UserHomeDir()
		o.TrustedRoot = filepath.Join(home, TrustedRootSubpath)
	}
	if o.ExpectedIdentity == "" {
		o.ExpectedIdentity = ExpectedIdentity
	}
	if o.ExpectedIssuer == "" {
		o.ExpectedIssuer = ExpectedIssuer
	}
	if o.ExpectedRepoID == "" {
		o.ExpectedRepoID = ExpectedRepoID
	}
	if o.Client == nil {
		o.Client = &http.Client{Timeout: 30 * time.Second}
	}
	if o.InitFn == nil {
		o.InitFn = func(ctx context.Context, trustedRoot string) error {
			if customTrustedRoot {
				if _, err := os.Stat(trustedRoot); err == nil {
					return nil
				}
			}
			return defaultInitTrustedRoot(ctx, o.CosignBin, trustedRoot)
		}
	}
	if o.VerifyFn == nil {
		o.VerifyFn = func(ctx context.Context, envPath, bundlePath, trustedRoot, issuer, identity string) error {
			return defaultCosignVerify(ctx, o.CosignBin, envPath, bundlePath, trustedRoot, issuer, identity)
		}
	}
}

func defaultInitTrustedRoot(ctx context.Context, cosignBin, trustedRoot string) error {
	initCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(initCtx, cosignBin, "initialize")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%w: cannot fetch Sigstore public keys: %s", ErrTemp, sanitizeLine(msg, 200))
	}
	if _, err := os.Stat(trustedRoot); err != nil {
		return fmt.Errorf("%w: Sigstore trusted root missing at %s", ErrTemp, trustedRoot)
	}
	return nil
}

func defaultCosignVerify(ctx context.Context, cosignBin, envPath, bundlePath, trustedRoot, issuer, identity string) error {
	vCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(vCtx, cosignBin,
		"verify-blob",
		"--bundle", bundlePath,
		"--trusted-root", trustedRoot,
		"--certificate-oidc-issuer", issuer,
		"--certificate-identity", identity,
		envPath,
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%w: %s", ErrRefused, sanitizeLine(msg, 240))
	}
	return nil
}

type ghRelease struct {
	TagName    string    `json:"tag_name"`
	Draft      bool      `json:"draft"`
	Prerelease bool      `json:"prerelease"`
	Assets     []ghAsset `json:"assets"`
}

type ghAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	URL                string `json:"url"`
}

// Resolve fetches, cryptographically verifies, and checks policy gates for the
// newest Groundcrew release.
func Resolve(ctx context.Context, opts Options) (Release, error) {
	opts.defaults()

	if opts.ReleaseURL != "" {
		return resolveDirect(ctx, opts)
	}
	return resolveFromGitHub(ctx, opts)
}

func resolveDirect(ctx context.Context, opts Options) (Release, error) {
	envBytes, status, err := fetchPublic(ctx, opts.Client, opts.ReleaseURL, 131072)
	if err != nil {
		return Release{}, fmt.Errorf("%w: cannot download release.env: %v", ErrTemp, err)
	}
	if status != http.StatusOK {
		return Release{}, fmt.Errorf("%w: release.env returned HTTP %d", ErrTemp, status)
	}
	bundleURL := opts.ReleaseURL + ".bundle"
	bundleBytes, bStatus, bErr := fetchPublic(ctx, opts.Client, bundleURL, 524288)
	if bErr != nil {
		return Release{}, fmt.Errorf("%w: cannot download release.env.bundle: %v", ErrTemp, bErr)
	}
	if bStatus == http.StatusNotFound {
		return Release{}, fmt.Errorf("%w: no valid signature for release.env (missing bundle)", ErrRefused)
	}
	if bStatus != http.StatusOK {
		return Release{}, fmt.Errorf("%w: release.env.bundle returned HTTP %d", ErrTemp, bStatus)
	}
	if err := opts.InitFn(ctx, opts.TrustedRoot); err != nil {
		return Release{}, err
	}
	rel, err := verifyAndParse(ctx, opts, envBytes, bundleBytes, "")
	if err != nil {
		return Release{}, err
	}
	if err := checkPolicies(rel, opts); err != nil {
		return Release{}, err
	}
	return rel, nil
}

func resolveFromGitHub(ctx context.Context, opts Options) (Release, error) {
	body, status, err := fetchPublic(ctx, opts.Client, opts.ReleasesAPIURL, 2*1024*1024)
	if err != nil {
		return Release{}, fmt.Errorf("%w: cannot reach GitHub releases: %v", ErrTemp, err)
	}
	if status != http.StatusOK {
		return Release{}, fmt.Errorf("%w: GitHub releases returned HTTP %d", ErrTemp, status)
	}
	var all []ghRelease
	if err := json.Unmarshal(body, &all); err != nil {
		return Release{}, fmt.Errorf("%w: invalid GitHub releases JSON", ErrTemp)
	}

	type item struct {
		ver       string
		envURL    string
		bundleURL string
	}
	var candidates []item
	for _, r := range all {
		if r.Draft || r.Prerelease || !strings.HasPrefix(r.TagName, "v") {
			continue
		}
		ver := strings.TrimPrefix(r.TagName, "v")
		if !ValidSemver(ver) {
			continue
		}
		var envURL, bundleURL string
		for _, a := range r.Assets {
			dl := a.BrowserDownloadURL
			if dl == "" {
				dl = a.URL
			}
			switch a.Name {
			case "release.env":
				envURL = dl
			case "release.env.bundle":
				bundleURL = dl
			}
		}
		if envURL == "" {
			continue
		}
		candidates = append(candidates, item{ver: ver, envURL: envURL, bundleURL: bundleURL})
	}
	if len(candidates) == 0 {
		return Release{}, fmt.Errorf("%w: no published release with release.env found", ErrTemp)
	}
	slices.SortFunc(candidates, func(a, b item) int {
		c, _ := CompareSemver(b.ver, a.ver)
		return c
	})

	top := candidates[0]
	if top.bundleURL == "" {
		return Release{}, fmt.Errorf("%w: version %s has no signature bundle", ErrRefused, top.ver)
	}
	envBytes, eStatus, eErr := fetchPublic(ctx, opts.Client, top.envURL, 131072)
	if eErr != nil || eStatus != http.StatusOK {
		return Release{}, fmt.Errorf("%w: cannot download release.env for %s", ErrTemp, top.ver)
	}
	bundleBytes, bStatus, bErr := fetchPublic(ctx, opts.Client, top.bundleURL, 524288)
	if bErr != nil || bStatus != http.StatusOK {
		return Release{}, fmt.Errorf("%w: cannot download release.env.bundle for %s", ErrTemp, top.ver)
	}
	if err := opts.InitFn(ctx, opts.TrustedRoot); err != nil {
		return Release{}, err
	}
	rel, err := verifyAndParse(ctx, opts, envBytes, bundleBytes, top.ver)
	if err != nil {
		return Release{}, err
	}

	// When skipping intermediate releases in automatic mode, check whether any
	// intermediate release between CurrentVersion and top.ver marked
	// GC_MANUAL_BELOW above CurrentVersion.
	if opts.Auto && ValidSemver(opts.CurrentVersion) && HigherSemver(rel.Version, opts.CurrentVersion) {
		for _, mid := range candidates[1:] {
			if !HigherSemver(mid.ver, opts.CurrentVersion) {
				break
			}
			if mid.bundleURL == "" {
				continue
			}
			mEnv, mES, mEE := fetchPublic(ctx, opts.Client, mid.envURL, 131072)
			mBun, mBS, mBE := fetchPublic(ctx, opts.Client, mid.bundleURL, 524288)
			if mEE != nil || mES != http.StatusOK || mBE != nil || mBS != http.StatusOK {
				return Release{}, fmt.Errorf("%w: cannot check intermediate release %s", ErrTemp, mid.ver)
			}
			mRel, mErr := verifyAndParse(ctx, opts, mEnv, mBun, mid.ver)
			if mErr != nil {
				return Release{}, mErr
			}
			if mRel.ManualBelow != "" && HigherSemver(mRel.ManualBelow, opts.CurrentVersion) {
				if rel.ManualBelow == "" || HigherSemver(mRel.ManualBelow, rel.ManualBelow) {
					rel.ManualBelow = mRel.ManualBelow
					if rel.DecideNote == "" {
						rel.DecideNote = mRel.DecideNote
					}
				}
			}
		}
	}

	if err := checkPolicies(rel, opts); err != nil {
		return Release{}, err
	}
	return rel, nil
}

func verifyAndParse(ctx context.Context, opts Options, envBytes, bundleBytes []byte, expectedTagVer string) (Release, error) {
	dir, err := os.MkdirTemp("", "gc-verify-*")
	if err != nil {
		return Release{}, fmt.Errorf("%w: %v", ErrTemp, err)
	}
	defer os.RemoveAll(dir)

	envPath := filepath.Join(dir, "release.env")
	bundlePath := filepath.Join(dir, "release.env.bundle")
	if err := os.WriteFile(envPath, envBytes, 0o600); err != nil {
		return Release{}, fmt.Errorf("%w: %v", ErrTemp, err)
	}
	if err := os.WriteFile(bundlePath, bundleBytes, 0o600); err != nil {
		return Release{}, fmt.Errorf("%w: %v", ErrTemp, err)
	}

	if err := opts.VerifyFn(ctx, envPath, bundlePath, opts.TrustedRoot, opts.ExpectedIssuer, opts.ExpectedIdentity); err != nil {
		if errors.Is(err, ErrTemp) || errors.Is(err, ErrRefused) {
			return Release{}, err
		}
		return Release{}, fmt.Errorf("%w: %v", ErrRefused, err)
	}

	oids, err := ExtractFulcioOIDs(bundleBytes)
	if err != nil {
		return Release{}, err
	}
	// Verify numeric repository ID (OID 1.15). OID 1.23 is intentionally not
	// checked because GitHub leaves it empty for our release signing job.
	if oids[OIDRepoID] != opts.ExpectedRepoID {
		return Release{}, fmt.Errorf("%w: repository ID mismatch (got %q, expected %q)", ErrRefused, oids[OIDRepoID], opts.ExpectedRepoID)
	}

	rel, err := ParseReleaseEnv(string(envBytes), opts.RequiredImagePrefix)
	if err != nil {
		return Release{}, err
	}
	if expectedTagVer != "" && rel.Version != expectedTagVer {
		return Release{}, fmt.Errorf("%w: signed version %s does not match release tag v%s", ErrRefused, rel.Version, expectedTagVer)
	}
	rel.CommitSHA = oids[OIDCommitSHA]
	return rel, nil
}

func checkPolicies(rel Release, opts Options) error {
	if ValidSemver(opts.CurrentVersion) && !HigherSemver(rel.Version, opts.CurrentVersion) {
		return fmt.Errorf("%w: %s is not newer than %s", ErrDowngrade, rel.Version, opts.CurrentVersion)
	}
	if !opts.Auto {
		return nil
	}
	if opts.SkipFile != "" && isSkipped(opts.SkipFile, rel.Version) {
		return fmt.Errorf("%w: version %s previously returned and is skipped until a newer release or manual retry", ErrNeedsHuman, rel.Version)
	}
	if rel.HasUnknown {
		return fmt.Errorf("%w: version %s contains unrecognized release.env fields (%s)", ErrNeedsHuman, rel.Version, strings.Join(rel.UnknownKeys, ", "))
	}
	if rel.ManualBelow != "" && ValidSemver(opts.CurrentVersion) && HigherSemver(rel.ManualBelow, opts.CurrentVersion) {
		msg := fmt.Sprintf("version %s requires your decision before updating from %s", rel.Version, opts.CurrentVersion)
		if rel.DecideNote != "" {
			msg += ": " + rel.DecideNote
		}
		return fmt.Errorf("%w: %s", ErrNeedsHuman, msg)
	}
	return nil
}

func isSkipped(path, ver string) bool {
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.TrimSpace(line) == ver {
			return true
		}
	}
	return false
}

// PublicUserAgent is sent on public GitHub API and asset fetches. GitHub's REST
// API rejects empty User-Agent headers with HTTP 403; this fixed constant sends
// no version, installation, project, or owner information.
const PublicUserAgent = "groundcrew"

// fetchPublic reads a public URL with no cookies, no auth, and a fixed constant
// User-Agent so no installation or owner identity is sent.
func fetchPublic(ctx context.Context, client *http.Client, addr string, maxBytes int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", PublicUserAgent)
	res, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, res.StatusCode, nil
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return nil, res.StatusCode, err
	}
	if int64(len(data)) > maxBytes {
		return nil, res.StatusCode, fmt.Errorf("response larger than %d bytes", maxBytes)
	}
	return data, res.StatusCode, nil
}

func sanitizeLine(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return s
}

// ExitCode maps an error from Resolve to its documented CLI exit code.
func ExitCode(err error) int {
	switch {
	case err == nil:
		return ExitOK
	case errors.Is(err, ErrRefused):
		return ExitRefused
	case errors.Is(err, ErrDowngrade):
		return ExitDowngrade
	case errors.Is(err, ErrNeedsHuman):
		return ExitNeedsHuman
	case errors.Is(err, ErrTemp):
		return ExitTemp
	default:
		return 1
	}
}
