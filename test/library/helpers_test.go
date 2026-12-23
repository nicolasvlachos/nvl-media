package library_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor        = testkit.Actor
	attach       = testkit.Attach
	ctx          = testkit.Ctx
	formAPI      = testkit.FormAPI
	invoice      = testkit.Invoice
	other        = testkit.Other
	picture      = testkit.Picture
	seedLibrary  = testkit.SeedLibrary
	serveRequest = testkit.ServeRequest
	setup        = testkit.Setup
	uploadLogo   = testkit.UploadLogo
	uploadPDF    = testkit.UploadPDF
	user         = testkit.User
	website      = testkit.Website
)

type (
	pruneFixture       = testkit.PruneFixture
	readInterceptor    = testkit.ReadInterceptor
	responseAttachment = testkit.ResponseAttachment
)
