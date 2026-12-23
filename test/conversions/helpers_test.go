package conversions_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor         = testkit.Actor
	attach        = testkit.Attach
	ctx           = testkit.Ctx
	errLostStatus = testkit.ErrLostStatus
	invoice       = testkit.Invoice
	newRebuild    = testkit.NewRebuild
	picture       = testkit.Picture
	recipe        = testkit.Recipe
	setup         = testkit.Setup
	stageDocument = testkit.StageDocument
	uploadLogo    = testkit.UploadLogo
	user          = testkit.User
	website       = testkit.Website
)

type (
	countedWrites   = testkit.CountedWrites
	lostJobStatus   = testkit.LostJobStatus
	readInterceptor = testkit.ReadInterceptor
)
