package httpapi_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor         = testkit.Actor
	ctx           = testkit.Ctx
	formAPI       = testkit.FormAPI
	invoice       = testkit.Invoice
	newPDFSession = testkit.NewPDFSession
	picture       = testkit.Picture
	seedLibrary   = testkit.SeedLibrary
	serveRequest  = testkit.ServeRequest
	setup         = testkit.Setup
	stageDocument = testkit.StageDocument
	uploadLogo    = testkit.UploadLogo
	uploadPDF     = testkit.UploadPDF
	user          = testkit.User
	website       = testkit.Website
)

type (
	finalRead          = testkit.FinalRead
	hookStore          = testkit.HookStore
	readInterceptor    = testkit.ReadInterceptor
	responseAttachment = testkit.ResponseAttachment
)
