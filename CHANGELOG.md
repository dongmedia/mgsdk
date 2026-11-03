# Changelog

## v0.2.0 (unreleased)

Brings the SDK in line with the current mediagateway API.

### Breaking

- Removed `Client.ListMedia`, `MediaQuery` and `MediaItem`. The gateway no longer
  serves `GET /media/list`; file listing is part of the dashboard API, which this
  SDK does not cover.
- `ValidatePath`, and every method that takes a remote path, rejects paths with a
  segment starting with `.`. The gateway already rejected them.
- `APIError.Code` is always a gRPC code name. Error bodies without a code (such as
  a reverse proxy's 502) used to carry the HTTP status text (`"Bad Gateway"`) and
  now carry the derived code (`"Unavailable"`).
- `IsNotFound` also matches gRPC `NotFound` errors, not only REST 404s.
- `signature.SignToken` returns `ErrNoExpiry` when `ExpiresAt` is not set.
- `UploadChunk`, `UploadStatus` and `AbortUpload` validate their input before
  sending (chunk numbers, file name, path, callback URL, upload ID), and
  `UploadChunk` rejects `Overwrite` together with a token.

### Added

- `Client.StatMedia` and `Client.OpenMedia`: `HEAD` and ranged `GET` on the public
  `/media/{path}` endpoint, for downloads over HTTP.
- `Code(err)`, `APIError.GRPCCode` and `IsAlreadyExists` give REST and gRPC errors
  the same handling.
- `Upload.ChecksumSHA256`: the gateway verifies it before storing the file.
- `MaxFileSize` (5 GiB), enforced by `UploadFile` and `UploadChunked`.
- `UploadChunked` resumes token uploads, taking the upload ID from the token.

### Changed

- `gatewaypb/media.proto` is synced with the gateway's copy (comments only; the
  wire protocol is unchanged).
