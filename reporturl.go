// Package reporturl gives generated reports expiring, signed download links in Laravel for Go.
//
// Store writes a file to a storage disk and records it. ReportURL.URL is a temporary signed
// URL to the package's download route, which checks the signature, the expiry and (for a
// report with an owner) that the logged-in user owns it. The report-url:prune command,
// scheduled daily, deletes expired reports and their files.
package reporturl

import (
	"context"
	"flag"
	"net/http"
	"path"
	"reflect"
	"strings"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/console"
	"go.laravel.com/db"
	"go.laravel.com/middleware"
	"go.laravel.com/model"
	"go.laravel.com/routing"
	"go.laravel.com/schedule"
	"go.laravel.com/schema"
	"go.laravel.com/storage"
	"go.laravel.com/str"
	"go.laravel.com/urls"
	"go.laravel.com/web"
)

// RouteName names the download route.
const RouteName = "report-url.download"

// noExpiryLink is how long the link of a report without an expiry works.
const noExpiryLink = 10 * 365 * 24 * time.Hour

// Config holds the package settings.
type Config struct {
	Disk      string        // REPORT_URL_DISK, default "local"
	Directory string        // REPORT_URL_DIRECTORY, default "report-urls"; each report gets <directory>/<uuid>/
	TTL       time.Duration // REPORT_URL_TTL (minutes), default 7 days; 0 = links never expire
	Prefix    string        // REPORT_URL_PREFIX, default "report-urls": the route is /<prefix>/{uuid}
	// REPORT_URL_RESTRICT_TO_OWNER, default true: a report with an owner downloads only for them.
	RestrictToOwner bool
}

// DefaultConfig is the config without env vars.
func DefaultConfig() Config {
	return Config{Disk: "local", Directory: "report-urls", TTL: 7 * 24 * time.Hour, Prefix: "report-urls", RestrictToOwner: true}
}

// Owner is who may download a report: a user kind and the user's id, both as strings.
type Owner struct {
	Kind string
	ID   string
}

// ReportURL is a stored report and its download link.
type ReportURL struct {
	ID               int64      `json:"id"`
	UUID             string     `json:"uuid"`
	Disk             string     `json:"disk"`
	Path             string     `json:"path"`
	FileName         string     `json:"file_name"`
	MimeType         *string    `json:"mime_type"`
	Size             int64      `json:"size"`
	OwnerType        *string    `json:"owner_type"`
	OwnerID          *string    `json:"owner_id"`
	Downloads        int64      `json:"downloads"`
	ExpiresAt        *time.Time `json:"expires_at"`
	LastDownloadedAt *time.Time `json:"last_downloaded_at"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

func (ReportURL) TableName() string { return "report_urls" }

// Deleting deletes the report's directory on its disk too.
func (r *ReportURL) Deleting(ctx context.Context) error {
	return storage.Use(r.Disk).DeleteDirectory(ctx, path.Dir(r.Path))
}

// IsExpired reports whether the report's link has run out.
func (r *ReportURL) IsExpired() bool {
	return r.ExpiresAt != nil && !r.ExpiresAt.After(time.Now())
}

// IsOwnedBy reports whether owner matches the report's owner (false for a report without one).
func (r *ReportURL) IsOwnedBy(owner *Owner) bool {
	return owner != nil && r.OwnerType != nil && r.OwnerID != nil && *r.OwnerType == owner.Kind && *r.OwnerID == owner.ID
}

// URL returns the temporary signed download URL. A report without an expiry gets a 10-year link.
// It fails without an APP_KEY.
func (r *ReportURL) URL(ctx context.Context) (string, error) {
	expires := time.Now().Add(noExpiryLink)
	if r.ExpiresAt != nil {
		expires = *r.ExpiresAt
	}
	return urls.TemporarySignedRouteUntil(ctx, RouteName, expires, "uuid", r.UUID)
}

// FindByUUID returns the report with uuid, or a *db.NotFoundError.
func FindByUUID(ctx context.Context, uuid string) (ReportURL, error) {
	return model.Query[ReportURL]().WhereEq("uuid", uuid).First(ctx)
}

// Package is the package: build it with New for the app's user type.
type Package struct {
	configure []func(cfg *Config)
	config    Config
	userKind  string
}

// New returns the package. U is the app's user model: its type name (User) is the owner kind
// of the reports Owner(ctx) gives. configure runs after the env vars.
func New[U any](configure ...func(cfg *Config)) *Package {
	p := &Package{configure: configure, userKind: reflect.TypeFor[U]().Name()}
	p.config = DefaultConfig()
	for _, c := range configure {
		c(&p.config)
	}
	return p
}

// From resolves the registered package.
func From(ctx context.Context) *Package { return laravel.ServicesOf[*Package](ctx) }

// Config returns the resolved config.
func (p *Package) Config() Config { return p.config }

// Register reads REPORT_URL_*, adds the migration, the download route, the
// report-url:prune command and its daily schedule.
func (p *Package) Register(app *laravel.Registrar) error {
	env := app.Env()
	cfg := DefaultConfig()
	cfg.Disk = env.String("REPORT_URL_DISK", cfg.Disk)
	cfg.Directory = env.String("REPORT_URL_DIRECTORY", cfg.Directory)
	cfg.TTL = time.Duration(env.Int("REPORT_URL_TTL", int(cfg.TTL/time.Minute))) * time.Minute
	cfg.Prefix = env.String("REPORT_URL_PREFIX", cfg.Prefix)
	cfg.RestrictToOwner = env.Bool("REPORT_URL_RESTRICT_TO_OWNER", cfg.RestrictToOwner)
	for _, c := range p.configure {
		c(&cfg)
	}
	p.config = cfg

	app.Services(p)
	app.Migrations(Migrations...)
	app.Web(func(route *routing.Router, _ *config.Config) {
		route.Get("/"+strings.Trim(cfg.Prefix, "/")+"/{uuid}", p.Download).Name(RouteName).
			Middleware(middleware.ValidateSignature{})
	})
	app.Commands(&PruneCommand{})
	app.Schedule(func(_ context.Context, s *schedule.Schedule) {
		s.Call("report-url:prune", func(ctx context.Context) error {
			_, err := Prune(ctx, false)
			return err
		}).Daily()
	})
	return nil
}

// Owner returns the logged-in user as an owner, or nil for a guest.
func (p *Package) Owner(ctx context.Context) *Owner {
	if id := auth.ID(ctx); id != "" {
		return &Owner{Kind: p.userKind, ID: id}
	}
	return nil
}

// safeFileName returns the last path segment, never empty, never a directory escape.
func safeFileName(fileName string) string {
	name := strings.ReplaceAll(fileName, `\`, "/")
	name = name[strings.LastIndex(name, "/")+1:]
	if name == "" || name == "." || name == ".." {
		return "report"
	}
	return name
}

// Store writes content to the configured disk as <directory>/<uuid>/<file name> and records
// it, expiring after the configured TTL. owner nil = anyone with the link may download it.
func (p *Package) Store(ctx context.Context, content []byte, fileName string, owner *Owner) (ReportURL, error) {
	return p.StoreFor(ctx, content, fileName, owner, p.config.TTL)
}

// StoreFor is Store with its own ttl; 0 = never expires.
func (p *Package) StoreFor(ctx context.Context, content []byte, fileName string, owner *Owner, ttl time.Duration) (ReportURL, error) {
	uuid := str.UUID()
	name := safeFileName(fileName)
	filePath := strings.Trim(p.config.Directory, "/") + "/" + uuid + "/" + name
	disk := storage.Use(p.config.Disk)
	if err := disk.Put(ctx, filePath, content); err != nil {
		return ReportURL{}, err
	}
	report := ReportURL{UUID: uuid, Disk: p.config.Disk, Path: filePath, FileName: name, Size: int64(len(content))}
	if mime, err := disk.MimeType(ctx, filePath); err == nil && mime != "" {
		report.MimeType = &mime
	}
	if ttl > 0 {
		report.ExpiresAt = new(time.Now().Add(ttl))
	}
	if owner != nil {
		report.OwnerType, report.OwnerID = &owner.Kind, &owner.ID
	}
	if err := model.Create(ctx, &report); err != nil {
		_ = disk.DeleteDirectory(ctx, path.Dir(filePath))
		return ReportURL{}, err
	}
	return report, nil
}

// Prune deletes expired reports (rows + files) and returns how many there were.
func Prune(ctx context.Context, dryRun bool) (int, error) {
	expired := model.Query[ReportURL]().WhereNotNull("expires_at").WhereLe("expires_at", time.Now())
	if dryRun {
		return expired.Count(ctx)
	}
	reports, err := expired.Get(ctx)
	if err != nil {
		return 0, err
	}
	for i := range reports {
		if err := model.Delete(ctx, &reports[i]); err != nil {
			return i, err
		}
	}
	return len(reports), nil
}

// Download is GET /<prefix>/{uuid}, behind ValidateSignature: 410 when expired, 404 when the
// file is gone, a guest on an owned report gets what Authenticate gives (login or 401),
// someone else's report 403.
func (p *Package) Download(r *web.Request) *web.Response {
	report, err := FindByUUID(r, r.PathValue("uuid"))
	if err != nil {
		return web.Fail(err) // a *db.NotFoundError is a 404
	}
	if report.IsExpired() {
		return web.Abort(http.StatusGone)
	}
	if p.config.RestrictToOwner && report.OwnerType != nil {
		owner := p.Owner(r)
		if owner == nil {
			return web.Fail(auth.ErrUnauthenticated)
		}
		if !report.IsOwnedBy(owner) {
			return web.Abort(http.StatusForbidden)
		}
	}

	disk := storage.From(r).Disk(report.Disk)
	if ok, err := disk.Exists(r, report.Path); err != nil {
		return web.Fail(err)
	} else if !ok {
		return web.Abort(http.StatusNotFound)
	}
	if err := model.Update(r, &report, db.Values{"downloads": report.Downloads + 1, "last_downloaded_at": time.Now()}); err != nil {
		return web.Fail(err)
	}
	return web.DiskDownload(disk, report.Path, report.FileName)
}

// PruneCommand is report-url:prune [--dry-run].
type PruneCommand struct{ dryRun bool }

func (*PruneCommand) Name() string        { return "report-url:prune" }
func (*PruneCommand) Description() string { return "Delete expired report URLs and their files" }
func (c *PruneCommand) Flags(flags *flag.FlagSet) {
	flags.BoolVar(&c.dryRun, "dry-run", false, "Only count what would be deleted")
}
func (c *PruneCommand) Run(ctx context.Context, out *console.Console) error {
	n, err := Prune(ctx, c.dryRun)
	if err != nil {
		return err
	}
	verb := "Deleted"
	if c.dryRun {
		verb = "Would delete"
	}
	out.Infof("%s %d report URL(s).", verb, n)
	return nil
}

// Migrations creates report_urls; Register adds it.
var Migrations = []db.Migration{{Name: "2026_12_06_200000_create_report_urls_table", Run: createTable}}

func createTable(ctx context.Context) error {
	return schema.Create(ctx, "report_urls", func(t *schema.Blueprint) {
		t.ID()
		t.String("uuid").Unique()
		t.String("disk")
		t.String("path")
		t.String("file_name")
		t.String("mime_type").Nullable()
		t.BigInteger("size")
		t.String("owner_type").Nullable()
		t.String("owner_id").Nullable()
		t.BigInteger("downloads").Default(0)
		t.Timestamp("expires_at").Nullable().Index()
		t.Timestamp("last_downloaded_at").Nullable()
		t.Timestamps()
		t.Index("owner_type", "owner_id")
	})
}
