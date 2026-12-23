package uploads_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor         = testkit.Actor
	attach        = testkit.Attach
	ctx           = testkit.Ctx
	newPDFSession = testkit.NewPDFSession
	other         = testkit.Other
	picture       = testkit.Picture
	setup         = testkit.Setup
	stageDocument = testkit.StageDocument
	syntheticPDF  = testkit.SyntheticPDF
	uploadLogo    = testkit.UploadLogo
	uploadPDF     = testkit.UploadPDF
	user          = testkit.User
	website       = testkit.Website
)

type (
	finalRead       = testkit.FinalRead
	readInterceptor = testkit.ReadInterceptor
	remote          = testkit.Remote
	syntheticBytes  = testkit.SyntheticBytes
)
