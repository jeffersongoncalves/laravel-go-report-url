package reporturl_test

import (
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/db"
	"go.laravel.com/db/sqlite"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"

	ru "github.com/jeffersongoncalves/laravel-go-report-url"
)

type User struct {
	ID       int64
	Email    string
	Password string
}

func (u User) AuthIdentifier() string    { return strconv.FormatInt(u.ID, 10) }
func (u User) AuthPassword() string      { return u.Password }
func (u User) AuthRememberToken() string { return "" }

func newApp(t *testing.T) *laraveltest.Client {
	t.Helper()
	return laraveltest.New(t, laravel.Options{
		Drivers:  []db.Driver{sqlite.Driver},
		Packages: []laravel.Package{ru.New[User]()},
	}, laraveltest.Env(map[string]string{
		"DATABASE_URL": "sqlite::memory:",
		"APP_URL":      "http://example.com", // the test client's host: signatures cover it
		"APP_KEY":      "base64:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	}), laraveltest.RefreshDatabase, laraveltest.FakeDisk("local"))
}

// pathOf strips scheme and host from a signed URL.
func pathOf(t *testing.T, signed string) string {
	t.Helper()
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatal(err)
	}
	return u.RequestURI()
}

func signedURL(t *testing.T, client *laraveltest.Client, report ru.ReportURL) string {
	t.Helper()
	link, err := report.URL(client.Context())
	if err != nil {
		t.Fatal(err)
	}
	return pathOf(t, link)
}

func TestAGuestReportDownloadsThroughItsSignedURL(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	report, err := ru.From(ctx).Store(ctx, []byte("a,b\n1,2\n"), "../../sales.csv", nil)
	if err != nil {
		t.Fatal(err)
	}
	if report.FileName != "sales.csv" || !strings.HasPrefix(report.Path, "report-urls/") || report.Size != 8 || report.ExpiresAt == nil {
		t.Fatalf("report = %+v", report)
	}
	client.Disk("local").AssertContents(report.Path, "a,b\n1,2\n")
	link := signedURL(t, client, report)
	if !strings.Contains(link, "expires=") || !strings.Contains(link, "signature=") {
		t.Fatalf("link = %s", link)
	}

	res := client.Get(link).AssertOK()
	if res.Body != "a,b\n1,2\n" {
		t.Errorf("body = %q", res.Body)
	}
	if cd := res.Header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "sales.csv") {
		t.Errorf("Content-Disposition = %q", cd)
	}
	stored, err := ru.FindByUUID(ctx, report.UUID)
	if err != nil || stored.Downloads != 1 || stored.LastDownloadedAt == nil {
		t.Errorf("stored = %+v, %v", stored, err)
	}
}

func TestAChangedOrUnsignedURLIsForbidden(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	report, err := ru.From(ctx).Store(ctx, []byte("x"), "x.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	client.Get("/report-urls/" + report.UUID).AssertStatus(403)
	client.Get(strings.Replace(signedURL(t, client, report), "signature=", "signature=0", 1)).AssertStatus(403)
}

func TestAnOwnedReportDownloadsOnlyForItsOwner(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	taylor, abigail := &User{ID: 1, Email: "taylor@laravel.com"}, &User{ID: 2, Email: "abigail@laravel.com"}
	report, err := ru.From(ctx).Store(ctx, []byte("secret"), "q3.pdf", &ru.Owner{Kind: "User", ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	link := signedURL(t, client, report)

	if got := client.ActingAs(taylor).Context(); ru.From(got).Owner(got) == nil || *ru.From(got).Owner(got) != (ru.Owner{Kind: "User", ID: "1"}) {
		t.Errorf("Owner = %+v", ru.From(got).Owner(got))
	}
	client.WithHeader("Accept", "application/json").Get(link).AssertStatus(401)
	client.ActingAs(abigail).Get(link).AssertStatus(403)
	client.ActingAs(taylor).Get(link).AssertOK()
}

func TestPruneDeletesExpiredReportsAndTheirFiles(t *testing.T) {
	client := newApp(t)
	ctx := client.Context()
	p := ru.From(ctx)
	old, _ := p.Store(ctx, []byte("old"), "old.csv", nil)
	fresh, _ := p.Store(ctx, []byte("new"), "new.csv", nil)
	forever, err := p.StoreFor(ctx, []byte("keep"), "keep.csv", nil, 0)
	if err != nil || forever.ExpiresAt != nil || !strings.Contains(signedURL(t, client, forever), "expires=") {
		t.Fatalf("forever = %+v, %v", forever, err)
	}

	if err := model.Update(ctx, &old, db.Values{"expires_at": time.Now().Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if !old.IsExpired() {
		t.Error("old not expired")
	}
	disk := client.Disk("local")
	if n, err := ru.Prune(ctx, true); err != nil || n != 1 {
		t.Fatalf("dry run = %d, %v", n, err)
	}
	disk.AssertExists(old.Path)
	if n, err := ru.Prune(ctx, false); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	disk.AssertMissing(old.Path)
	disk.AssertExists(fresh.Path)
	if _, err := ru.FindByUUID(ctx, old.UUID); !db.IsNotFound(err) {
		t.Errorf("old still there: %v", err)
	}
	if _, err := ru.FindByUUID(ctx, fresh.UUID); err != nil {
		t.Errorf("fresh gone: %v", err)
	}
}
