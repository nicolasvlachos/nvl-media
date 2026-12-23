.PHONY: web-check native soak check test integration laravel-host herd api codecs coverage coverage-check coverage-all fuzz live r2 herd-r2 release-test stress consumer restore-drill compatibility worker-check scanner-check
check:
	bash internal/scripts/check.sh
web-check:
	$(PYTHON) internal/scripts/client.py --check
	node --test media/web/client.test.mjs media/web/view.test.mjs
	tsc --strict --noEmit --target es2022 --module nodenext media/web/client.types.mts
test:
	go test -race ./...
integration:
	@test -n "$$NVL_TEST_POSTGRES_DSN" || (echo "Set NVL_TEST_POSTGRES_DSN to a dedicated PostgreSQL test DB"; exit 1)
	cd test/integration/postgres && go test -race -v ./...
	cd adapters/laravel && go test -race -v ./...
laravel-host:
	bash internal/scripts/laravel-host.sh
PYTHON ?= python3
herd:
	$(PYTHON) internal/scripts/live.py herd
live:
	$(PYTHON) internal/scripts/live.py live
r2:
	$(PYTHON) -B internal/scripts/r2.py direct
herd-r2:
	$(PYTHON) -B internal/scripts/r2.py herd
native:
	$(PYTHON) internal/scripts/live.py native
soak:
	NVL_SOAK=$${NVL_SOAK:-2h} go test -tags=soak -timeout 5h -count=1 -v -run '^TestMixedSoak$$' ./test/service
release-test:
	$(PYTHON) internal/scripts/live.py release
codecs:
	@test -n "$$NVL_TEST_MAGICK" || (echo "Set NVL_TEST_MAGICK to the worker's absolute ImageMagick 7 path"; exit 1)
	go test -race -count=1 -v -run '^Test(NativeFramesAndProfiles|TemporaryResourceFailures|PartialSeeker|ImageInputBudget|EffectiveWorkerPolicy|VariationDimensions|WorkerPolicyRecovery|ProcessorCancellation|MissingWorkerPolicy|MagickAvailability|MagickWebP|MagickAVIFDelivery|RenderMatrix|DoctorMagickCodecReadiness|Geometry|Matte|CodecPairs|CropBounds|OrientedFit|FitBounds|OrientedCrops|PixelTieBreak|ColorModels|GeometryMatrix|ReaderPosition|ConcurrentConversions)$$' ./test/conversions ./media/processor
stress:
	@test -n "$$NVL_TEST_POSTGRES_DSN" && test -n "$$NVL_TEST_MAGICK" || (echo "Set an isolated PostgreSQL DSN and a worker executable"; exit 1)
	cd test/integration/postgres && NVL_TEST_STRESS=1 go test -count=1 -race -v -run '^Test(ConcurrentWriters|LargeDeadlineHistory|WorkerInterruption)$$' .
	NVL_TEST_STRESS=1 go test -count=1 -race -v -run '^Test(ConcurrentConversions|BurstConversions)$$' ./media/processor
	NVL_TEST_STRESS=1 go test -count=1 -race -v -run '^TestPlacementModel$$' ./test/placements
compatibility:
	@set -e; snapshot=$$(mktemp); trap 'rm -f "$$snapshot"' EXIT; \
	GOWORK=off go run internal/scripts/compatibility.go >"$$snapshot"; \
	diff -u docs/compatibility.txt "$$snapshot"
worker-check:
	@test -n "$$NVL_TEST_MAGICK" || (echo "Set NVL_TEST_MAGICK to the worker executable"; exit 1)
	go test -count=1 -v -run '^TestWorker$$' ./internal/scripts/testdata/preflight
scanner-check:
	go test -count=1 -v -run '^Test(VersionParsing|Scanner)$$' ./internal/scripts/testdata/preflight
restore-drill:
	bash internal/scripts/restore-drill.sh
consumer:
	$(PYTHON) internal/scripts/test-consumer.py
api:
	go run ./internal/cmd/apicatalog
	$(PYTHON) internal/scripts/client.py

coverage:
	go test -coverpkg=./... -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out

coverage-check:
	bash internal/scripts/coverage-check.sh

coverage-all:
	bash internal/scripts/coverage-all.sh

FUZZTIME ?= 15s
fuzz:
	go test ./media/httpmedia -run '^$$' -fuzz '^FuzzFormEnvelope$$' -fuzztime=$(FUZZTIME) -parallel=2
	go test ./media/httpmedia -run '^$$' -fuzz '^FuzzStrictQuery$$' -fuzztime=$(FUZZTIME) -parallel=2
	go test ./media/httpmedia -run '^$$' -fuzz '^FuzzPatch$$' -fuzztime=$(FUZZTIME) -parallel=2
	go test ./media/httpmedia -run '^$$' -fuzz '^FuzzETag$$' -fuzztime=$(FUZZTIME) -parallel=2
	go test ./media/processor -run '^$$' -fuzz '^FuzzOrientation$$' -fuzztime=$(FUZZTIME) -parallel=2
	go test ./media/processor -run '^$$' -fuzz '^FuzzColorProfile$$' -fuzztime=$(FUZZTIME) -parallel=2
