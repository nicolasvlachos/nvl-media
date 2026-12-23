package delivery_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor      = testkit.Actor
	attach     = testkit.Attach
	ctx        = testkit.Ctx
	invoice    = testkit.Invoice
	picture    = testkit.Picture
	setup      = testkit.Setup
	uploadLogo = testkit.UploadLogo
	website    = testkit.Website
)

type (
	hookStore       = testkit.HookStore
	readInterceptor = testkit.ReadInterceptor
)
