package recovery_test

import "github.com/nicolasvlachos/nvl-media/internal/testkit"

var (
	actor         = testkit.Actor
	ctx           = testkit.Ctx
	errLostStatus = testkit.ErrLostStatus
	invoice       = testkit.Invoice
	newPDFSession = testkit.NewPDFSession
	other         = testkit.Other
	picture       = testkit.Picture
	setup         = testkit.Setup
	stageDocument = testkit.StageDocument
	uploadLogo    = testkit.UploadLogo
	user          = testkit.User
	website       = testkit.Website
)

type (
	blockingProcessor = testkit.BlockingProcessor
	countedWrites     = testkit.CountedWrites
	hookStore         = testkit.HookStore
	lostJobStatus     = testkit.LostJobStatus
	readInterceptor   = testkit.ReadInterceptor
)
