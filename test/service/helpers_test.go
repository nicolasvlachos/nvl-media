package service_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor         = testkit.Actor
	attach        = testkit.Attach
	ctx           = testkit.Ctx
	formAPI       = testkit.FormAPI
	invoice       = testkit.Invoice
	newPDFSession = testkit.NewPDFSession
	newRebuild    = testkit.NewRebuild
	other         = testkit.Other
	picture       = testkit.Picture
	recipe        = testkit.Recipe
	setup         = testkit.Setup
	stageDocument = testkit.StageDocument
	syntheticPDF  = testkit.SyntheticPDF
	uploadLogo    = testkit.UploadLogo
	uploadPDF     = testkit.UploadPDF
	user          = testkit.User
	website       = testkit.Website
)

type (
	rebuildFixture = testkit.RebuildFixture
	remote         = testkit.Remote
)
