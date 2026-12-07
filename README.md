![Laravel Go Report URL](banners/laravel-go-report-url.png)

# Laravel Go Report URL

[![Release](https://img.shields.io/github/v/release/jeffersongoncalves/laravel-go-report-url?style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-report-url/releases)
[![Tests](https://img.shields.io/github/actions/workflow/status/jeffersongoncalves/laravel-go-report-url/tests.yml?branch=main&label=tests&style=flat-square)](https://github.com/jeffersongoncalves/laravel-go-report-url/actions/workflows/tests.yml)
[![License](https://img.shields.io/github/license/jeffersongoncalves/laravel-go-report-url?style=flat-square)](LICENSE.md)

Expiring, signed download links for generated reports in [Laravel for Go](https://go.laravel.com):

- `Store` writes a file to a storage disk as `<directory>/<uuid>/<file name>` and records it;
- `URL` is a temporary signed link to the package's download route;
- the route checks the signature, the expiry and, for a report with an owner, that the logged-in user owns it;
- `report-url:prune`, scheduled daily, deletes expired reports and their files.

Go port of [jeffersongoncalves/laravel-report-url](https://github.com/jeffersongoncalves/laravel-report-url). The laravel-saved-filter email integration isn't ported (Laravel for Go's saved filters have no reports).

> Laravel for Go is in beta (0.x). This module follows it and may break with it until 1.0.

## Installation

```bash
go get github.com/jeffersongoncalves/laravel-go-report-url
```

```go
import reporturl "github.com/jeffersongoncalves/laravel-go-report-url"

laravel.Options{
	Packages: []laravel.Package{reporturl.New[models.User]()},
}
```

The type argument is your user model: its type name (`User`) is the owner kind of the reports `Owner(ctx)` gives. Registering adds the `report_urls` migration, the `report-url.download` route (behind `ValidateSignature`), the prune command and its daily schedule. Signing needs `APP_KEY`, and `APP_URL` must be the host users open the link on.

## Configuration

| Env | Default | Meaning |
|---|---|---|
| `REPORT_URL_DISK` | `local` | Storage disk for the files |
| `REPORT_URL_DIRECTORY` | `report-urls` | Directory on the disk |
| `REPORT_URL_TTL` | `10080` (7 days) | Minutes a link works; `0` = never expires (the link is signed for 10 years) |
| `REPORT_URL_PREFIX` | `report-urls` | The route is `/<prefix>/{uuid}` |
| `REPORT_URL_RESTRICT_TO_OWNER` | `true` | A report with an owner downloads only for them |

## Usage

```go
func export(r *web.Request) *web.Response {
	p := reporturl.From(r)
	report, err := p.Store(r, csv, "sales.csv", p.Owner(r)) // nil owner = anyone with the link
	if err != nil {
		return web.Fail(err)
	}
	link, err := report.URL(r)
	if err != nil {
		return web.Fail(err)
	}
	return web.JSON(map[string]string{"url": link})
}
```

- `StoreFor(ctx, content, name, owner, ttl)` overrides the TTL; `0` never expires.
- The file name is reduced to its last path segment (`../../sales.csv` → `sales.csv`).
- The download answers `403` for a missing or changed signature, `404` for an unknown report or a missing file, and `410` once the report expired. On an owned report, a guest gets what `Authenticate` gives (the login page, or `401` for JSON) and another user gets `403`.
- Each download bumps `downloads` and `last_downloaded_at`. Deleting a `ReportURL` row deletes its directory too.
- Errors come back as `error` (PHP throws).

## Commands

```bash
go run . report-url:prune [--dry-run]
```

## Testing

```bash
go test ./...
```

## License

The MIT License (MIT). See [LICENSE](LICENSE.md).
