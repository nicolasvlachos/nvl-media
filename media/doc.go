// Package media stores files once and attaches them to any number of records.
//
// An asset is a stored file with immutable revisions. An attachment places an
// asset in a named slot of an owner, such as the logo of a website, and can be
// pinned to one revision. Slots decide which files are accepted, where they are
// stored and which thumbnails are made.
//
// Create a [Service] with [New]. It needs a repository, storage disks, slots,
// an [Authorizer], an [OwnerResolver] and a [Scanner]. Nothing is permitted by
// default. Work with one owner through [Service.For]:
//
//	gallery := svc.For(product).Slot("gallery")
//	saved, err := gallery.Upload(ctx, actor, "front.jpg", file)
//
// The core uses only the standard library. Related packages:
//
//   - database/postgres stores records durably, database/memory is for tests
//   - storage keeps files on local disks, and adapters/s3 in S3 or Cloudflare R2
//   - processor makes thumbnails, scanner checks uploads, fetch downloads from URLs
//   - httpmedia serves the HTTP API and downloads, web is an optional manager
//   - adapters/laravel integrates with Laravel Go
//
// Run [Service.RunNext] and [Service.Reconcile] continuously in a worker, and
// [Service.Doctor] before serving traffic.
package media
