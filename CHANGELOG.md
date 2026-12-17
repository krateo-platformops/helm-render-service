# Changelog

## Unreleased

### Added

- `GET /openapi.json`: an OpenAPI 3.1 description of every route (`POST /render`, `POST /diff`,
  `POST /inspect`, `GET /healthz`, `GET /openapi.json`) with request and response shapes. It
  declares no security because the service enforces none.
- `internal/server/openapi_test.go`: fails when the registered routes and the document differ,
  or when the document declares a security the router does not enforce.

### Changed

- Routes are registered through `newMux`, which also returns the list of patterns it registered.
  No route, status or header changed.
