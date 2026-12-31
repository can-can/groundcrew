package relverify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadV020(t *testing.T) (envBytes, bundleBytes []byte) {
	t.Helper()
	envBytes, err := os.ReadFile(filepath.Join("testdata", "v0.2.0", "release_env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	bundleBytes, err = os.ReadFile(filepath.Join("testdata", "v0.2.0", "release.env.bundle"))
	if err != nil {
		t.Fatal(err)
	}
	return envBytes, bundleBytes
}

func TestExtractFulcioOIDsFromRealV020Bundle(t *testing.T) {
	_, bundle := loadV020(t)
	oids, err := ExtractFulcioOIDs(bundle)
	if err != nil {
		t.Fatalf("ExtractFulcioOIDs: %v", err)
	}
	if oids[OIDRepoID] != ExpectedRepoID {
		t.Fatalf("OID 1.15 = %q, want %q", oids[OIDRepoID], ExpectedRepoID)
	}
	if oids[OIDCommitSHA] != "47c7a85b97b8c6096e4d987a3278149007bc9e2f" {
		t.Fatalf("OID 1.13 = %q, want v0.2.0 commit SHA", oids[OIDCommitSHA])
	}
	if oids["1.3.6.1.4.1.57264.1.23"] != "" {
		t.Fatalf("OID 1.23 = %q, want empty", oids["1.3.6.1.4.1.57264.1.23"])
	}
}

func TestResolveValidSignedRelease(t *testing.T) {
	envBytes, bundleBytes := loadV020(t)
	var sawUA string
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawUA = r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/releases":
			_ = json.NewEncoder(w).Encode([]ghRelease{
				{
					TagName: "v0.2.0",
					Assets: []ghAsset{
						{Name: "release.env", BrowserDownloadURL: srv.URL + "/v0.2.0/release.env"},
						{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/v0.2.0/release.env.bundle"},
					},
				},
			})
		case "/v0.2.0/release.env":
			_, _ = w.Write(envBytes)
		case "/v0.2.0/release.env.bundle":
			_, _ = w.Write(bundleBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	rel, err := Resolve(context.Background(), Options{
		CurrentVersion: "0.1.0",
		Auto:           true,
		ReleasesAPIURL: srv.URL + "/releases",
		Client:         srv.Client(),
		InitFn:         func(context.Context, string) error { return nil },
		VerifyFn:       func(context.Context, string, string, string, string, string) error { return nil },
	})
	if err != nil {
		t.Fatalf("Resolve failed: %v", err)
	}
	if rel.Version != "0.2.0" {
		t.Fatalf("Version = %q, want 0.2.0", rel.Version)
	}
	if sawUA != PublicUserAgent {
		t.Fatalf("User-Agent = %q, want %q", sawUA, PublicUserAgent)
	}
}

func TestResolveRejectsBadSignatureWrongRepoIDAndMissingBundle(t *testing.T) {
	envBytes, bundleBytes := loadV020(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases-nobundle":
			_ = json.NewEncoder(w).Encode([]ghRelease{{
				TagName: "v0.2.0",
				Assets:  []ghAsset{{Name: "release.env", BrowserDownloadURL: srv.URL + "/release.env"}},
			}})
		case "/releases":
			_ = json.NewEncoder(w).Encode([]ghRelease{{
				TagName: "v0.2.0",
				Assets: []ghAsset{
					{Name: "release.env", BrowserDownloadURL: srv.URL + "/release.env"},
					{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/release.env.bundle"},
				},
			}})
		case "/release.env":
			_, _ = w.Write(envBytes)
		case "/release.env.bundle":
			_, _ = w.Write(bundleBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Scenario 25: missing bundle -> ErrRefused (exit 10).
	_, err := Resolve(context.Background(), Options{
		CurrentVersion: "0.1.0",
		ReleasesAPIURL: srv.URL + "/releases-nobundle",
		Client:         srv.Client(),
	})
	if !errors.Is(err, ErrRefused) || ExitCode(err) != ExitRefused {
		t.Fatalf("missing bundle: got %v (code %d), want ErrRefused", err, ExitCode(err))
	}

	// Scenario 25: cosign verification failure -> ErrRefused.
	_, err = Resolve(context.Background(), Options{
		CurrentVersion: "0.1.0",
		ReleasesAPIURL: srv.URL + "/releases",
		Client:         srv.Client(),
		InitFn:         func(context.Context, string) error { return nil },
		VerifyFn: func(context.Context, string, string, string, string, string) error {
			return errors.New("signature does not match")
		},
	})
	if !errors.Is(err, ErrRefused) {
		t.Fatalf("cosign fail: got %v, want ErrRefused", err)
	}

	// Scenario 25: OID 1.15 repository ID mismatch -> ErrRefused.
	_, err = Resolve(context.Background(), Options{
		CurrentVersion: "0.1.0",
		ReleasesAPIURL: srv.URL + "/releases",
		ExpectedRepoID: "9999999",
		Client:         srv.Client(),
		InitFn:         func(context.Context, string) error { return nil },
		VerifyFn:       func(context.Context, string, string, string, string, string) error { return nil },
	})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "repository ID mismatch") {
		t.Fatalf("repo ID mismatch: got %v, want ErrRefused", err)
	}
}

func TestResolveRejectsDowngrade(t *testing.T) {
	envBytes, bundleBytes := loadV020(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			_ = json.NewEncoder(w).Encode([]ghRelease{{
				TagName: "v0.2.0",
				Assets: []ghAsset{
					{Name: "release.env", BrowserDownloadURL: srv.URL + "/release.env"},
					{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/release.env.bundle"},
				},
			}})
		case "/release.env":
			_, _ = w.Write(envBytes)
		case "/release.env.bundle":
			_, _ = w.Write(bundleBytes)
		}
	}))
	defer srv.Close()

	// Scenario 26: older or equal signed version must not downgrade.
	for _, cur := range []string{"0.2.0", "0.3.0"} {
		_, err := Resolve(context.Background(), Options{
			CurrentVersion: cur,
			ReleasesAPIURL: srv.URL + "/releases",
			Client:         srv.Client(),
			InitFn:         func(context.Context, string) error { return nil },
			VerifyFn:       func(context.Context, string, string, string, string, string) error { return nil },
		})
		if !errors.Is(err, ErrDowngrade) || ExitCode(err) != ExitDowngrade {
			t.Fatalf("current %s: got %v (code %d), want ErrDowngrade", cur, err, ExitCode(err))
		}
	}
}

func TestResolveTemporaryNetworkAndTUFErrorNotRefused(t *testing.T) {
	envBytes, bundleBytes := loadV020(t)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases":
			_ = json.NewEncoder(w).Encode([]ghRelease{{
				TagName: "v0.2.0",
				Assets: []ghAsset{
					{Name: "release.env", BrowserDownloadURL: srv.URL + "/release.env"},
					{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/release.env.bundle"},
				},
			}})
		case "/release.env":
			_, _ = w.Write(envBytes)
		case "/release.env.bundle":
			_, _ = w.Write(bundleBytes)
		}
	}))
	defer srv.Close()

	// Scenario 27: TUF init failure is temporary, NOT signature refusal.
	_, err := Resolve(context.Background(), Options{
		CurrentVersion: "0.1.0",
		ReleasesAPIURL: srv.URL + "/releases",
		Client:         srv.Client(),
		InitFn: func(context.Context, string) error {
			return errors.Join(ErrTemp, errors.New("offline"))
		},
	})
	if !errors.Is(err, ErrTemp) || errors.Is(err, ErrRefused) {
		t.Fatalf("TUF init failure: got %v, want ErrTemp", err)
	}
}

func TestResolveAutoGatesSkipUnknownAndSkippedManualBelow(t *testing.T) {
	_, bundleBytes := loadV020(t)
	img := DefaultImagePrefix + strings.Repeat("a", 64)
	env030 := "GC_VERSION=0.3.0\nGC_SETUP_IMAGE=" + img + "\nGC_MANUAL_BELOW=0.3.0\nGC_DECIDE_NOTE=Back up volumes first.\n"
	env031 := "GC_VERSION=0.3.1\nGC_SETUP_IMAGE=" + img + "\n"
	envUnknown := "GC_VERSION=0.3.2\nGC_SETUP_IMAGE=" + img + "\nGC_FUTURE_FLAG=1\n"

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases-skip-mid":
			_ = json.NewEncoder(w).Encode([]ghRelease{
				{
					TagName: "v0.3.1",
					Assets: []ghAsset{
						{Name: "release.env", BrowserDownloadURL: srv.URL + "/0.3.1.env"},
						{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/bundle"},
					},
				},
				{
					TagName: "v0.3.0",
					Assets: []ghAsset{
						{Name: "release.env", BrowserDownloadURL: srv.URL + "/0.3.0.env"},
						{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/bundle"},
					},
				},
			})
		case "/releases-unknown":
			_ = json.NewEncoder(w).Encode([]ghRelease{{
				TagName: "v0.3.2",
				Assets: []ghAsset{
					{Name: "release.env", BrowserDownloadURL: srv.URL + "/0.3.2.env"},
					{Name: "release.env.bundle", BrowserDownloadURL: srv.URL + "/bundle"},
				},
			}})
		case "/0.3.0.env":
			_, _ = w.Write([]byte(env030))
		case "/0.3.1.env":
			_, _ = w.Write([]byte(env031))
		case "/0.3.2.env":
			_, _ = w.Write([]byte(envUnknown))
		case "/bundle":
			_, _ = w.Write(bundleBytes)
		}
	}))
	defer srv.Close()

	baseOpts := Options{
		CurrentVersion: "0.2.0",
		Auto:           true,
		Client:         srv.Client(),
		InitFn:         func(context.Context, string) error { return nil },
		VerifyFn:       func(context.Context, string, string, string, string, string) error { return nil },
	}

	// Scenario 29: skipping 0.3.0 (which sets GC_MANUAL_BELOW=0.3.0) to 0.3.1 still stops auto.
	o1 := baseOpts
	o1.ReleasesAPIURL = srv.URL + "/releases-skip-mid"
	_, err := Resolve(context.Background(), o1)
	if !errors.Is(err, ErrNeedsHuman) || !strings.Contains(err.Error(), "Back up volumes first.") {
		t.Fatalf("skipped GC_MANUAL_BELOW: got %v, want ErrNeedsHuman with decide note", err)
	}

	// Manual update bypasses GC_MANUAL_BELOW gate after owner clicks.
	o1.Auto = false
	rel, err := Resolve(context.Background(), o1)
	if err != nil || rel.Version != "0.3.1" {
		t.Fatalf("manual across GC_MANUAL_BELOW: got %v, %v", rel, err)
	}

	// Scenario 30: unknown release.env field stops auto, allowed on manual click.
	o2 := baseOpts
	o2.ReleasesAPIURL = srv.URL + "/releases-unknown"
	_, err = Resolve(context.Background(), o2)
	if !errors.Is(err, ErrNeedsHuman) || !strings.Contains(err.Error(), "GC_FUTURE_FLAG") {
		t.Fatalf("unknown line in auto: got %v, want ErrNeedsHuman", err)
	}
	o2.Auto = false
	if _, err := Resolve(context.Background(), o2); err != nil {
		t.Fatalf("unknown line in manual: got %v", err)
	}

	// Scenario 24: bad version recorded in skip file is skipped in auto, allowed in manual.
	skipPath := filepath.Join(t.TempDir(), "release-skip")
	if err := os.WriteFile(skipPath, []byte("0.3.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o3 := baseOpts
	o3.CurrentVersion = "0.3.0"
	o3.SkipFile = skipPath
	o3.ReleasesAPIURL = srv.URL + "/releases-skip-mid"
	_, err = Resolve(context.Background(), o3)
	if !errors.Is(err, ErrNeedsHuman) || !strings.Contains(err.Error(), "skipped") {
		t.Fatalf("skip file in auto: got %v, want ErrNeedsHuman", err)
	}
	o3.Auto = false
	if _, err := Resolve(context.Background(), o3); err != nil {
		t.Fatalf("skip file in manual retry: got %v", err)
	}
}
