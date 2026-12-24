SHELL := /bin/bash

# Tools downloaded by hack scripts (istioctl, ko, ...) live in ./bin and are
# never installed globally.
export PATH := $(CURDIR)/bin:$(PATH)

.PHONY: web web-deps test test-integration lint image-osrm image-places-data images up down reset e2e e2e-ui e2e-lockdown e2e-load e2e-offline soak spike-up spike-down spike-images spike-workloads spike-check

# Installs the web dependencies when node_modules is missing or older than
# the lockfile. The stamp is written after a successful npm ci.
web-deps: web/node_modules/.stamp

web/node_modules/.stamp: web/package-lock.json web/package.json
	cd web && npm ci && touch node_modules/.stamp

# Builds the rider app into services/web/dist, which the web service embeds.
# Old output is removed first (keeping .gitkeep) so stale hashed assets don't
# pile up in the image.
web: web-deps
	find services/web/dist -mindepth 1 ! -name .gitkeep -delete
	cd web && npm run build

test: web-deps
	go test ./...
	cd web && npm run typecheck && npm test

# Runs the testcontainers-backed integration suite. Ryuk (the resource
# reaper) doesn't run under podman, so it's disabled; and testcontainers'
# default Docker socket path isn't where podman puts its socket, so
# DOCKER_HOST is pointed at the podman machine's socket when there is one and
# DOCKER_HOST isn't already set. Linux hosts can have podman without a
# machine, and use the default socket. Packages run one at a time (-p 1):
# parallel containers collide on podman's port forwarding. -count=1 because
# results depend on the containers, not just the code.
test-integration:
	docker_host="$$DOCKER_HOST"; \
	if [ -z "$$docker_host" ]; then \
		socket="$$(podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}' 2>/dev/null)"; \
		docker_host="$${socket:+unix://$$socket}"; \
	fi; \
	TESTCONTAINERS_RYUK_DISABLED=true DOCKER_HOST="$$docker_host" go test -p 1 -count=1 -tags integration ./...

lint: web-deps
	set -e; source hack/lib.sh; source deploy/platform/versions.env; \
	BIN_DIR="$(CURDIR)/bin"; install_golangci_lint
	bin/golangci-lint run ./...
	cd web && npm run lint && npm run typecheck

# Builds the OSRM routing image (images/osrm) from the pinned San Francisco
# extract (images/osrm/extract.env) and the pinned OSRM base image
# (deploy/platform/versions.env). CONTAINER_CLI overrides the container CLI
# used (defaults to podman if present, else docker).
CONTAINER_CLI ?= $(shell command -v podman >/dev/null 2>&1 && echo podman || echo docker)

image-osrm:
	set -a; \
	source deploy/platform/versions.env; \
	source images/osrm/extract.env; \
	set +a; \
	$(CONTAINER_CLI) build \
		--build-arg OSRM_IMAGE="$$OSRM_IMAGE" \
		--build-arg DEBIAN_IMAGE="$$DEBIAN_IMAGE" \
		--build-arg EXTRACT_URL="$$EXTRACT_URL" \
		--build-arg EXTRACT_SHA256="$$EXTRACT_SHA256" \
		-t hail-osrm:dev \
		-f images/osrm/Dockerfile \
		images/osrm

# Builds the places gazetteer image (images/places-data) from the same pinned
# extract as the OSRM image.
image-places-data:
	set -a; \
	source deploy/platform/versions.env; \
	source images/osrm/extract.env; \
	set +a; \
	$(CONTAINER_CLI) build \
		--build-arg DEBIAN_IMAGE="$$DEBIAN_IMAGE" \
		--build-arg BUSYBOX_IMAGE="$$BUSYBOX_IMAGE" \
		--build-arg EXTRACT_URL="$$EXTRACT_URL" \
		--build-arg EXTRACT_SHA256="$$EXTRACT_SHA256" \
		-t hail-places-data:dev \
		-f images/places-data/Dockerfile \
		images/places-data

# Builds every service with ko and loads the images, plus hail-osrm:dev and
# hail-places-data:dev, into the kind cluster (created if missing).
images:
	hack/images.sh

up:
	hack/up.sh

down:
	hack/down.sh

# Resets the running demo through ops-api (port-forwarded): reverts every
# scenario, clears trips and restarts the stateful services. Keeps guests
# and every non-guest ride.
reset:
	hack/reset.sh

# e2e, e2e-ui, e2e-lockdown, e2e-load, soak and reset run against
# KUBE_CONTEXT, APP_NS, INFRA_NS and PUBLIC_URL (defaults in hack/lib.sh). The
# API tests also read JAEGER_URL, where empty skips the trace check.

# Needs `make up`; drives the deployed ride loop through the kgateway ingress.
# Ride budgets grow with each leg's published speed (see follow in
# test/e2e/ride_test.go), and are largest for legs paced at the speed cap;
# -timeout comfortably exceeds twice their combined bound, so a real hang
# still fails through a bounded internal wait (and its own t.Cleanup)
# rather than go test's own timeout killing the process first.
e2e:
	go test -tags e2e ./test/e2e/... -count=1 -v -timeout 120m

# Needs `make up`; drives the browser with Playwright on desktop and phone
# viewports in both themes: booking a ride to completion, trip history, guest
# join (the guest it creates deletes itself), then the presenter console,
# which steps scenarios and resets the demo. Not part of `make e2e`, and never
# run alongside it: both book rides as the same demo riders, and one rider can
# hold only one active ride. Chromium is installed on first
# use; screenshots land in web/e2e/screenshots/. HAIL_FIXTURE_PASSWORD
# defaults to FIXTURE_PASSWORD in the Secret keycloak-credentials.
e2e-ui: web-deps
	set -eo pipefail; source hack/lib.sh; require_target; \
	cd web; npx playwright install chromium; \
	if [ -z "$$HAIL_FIXTURE_PASSWORD" ]; then \
		HAIL_FIXTURE_PASSWORD="$$(kubectl --context "$$KUBE_CONTEXT" -n "$$INFRA_NS" get secret keycloak-credentials \
			-o jsonpath='{.data.FIXTURE_PASSWORD}' | base64 -d)"; \
		export HAIL_FIXTURE_PASSWORD; \
	fi; \
	npx playwright test -c e2e/playwright.config.ts

# Needs `make up`; runs `make e2e`, then `make e2e-ui`, with zero-trust at
# step 2 (the lock-down) and reverts it on exit. Both skip the tests that
# change scenario state (HAIL_LOCKDOWN=1).
e2e-lockdown:
	hack/e2e-lockdown.sh

# Fills the session with HAIL_GUEST_LOAD guests who each book one ride at
# once, waits for every ride to end, then ends the session, which deletes
# every guest and resets the demo.
e2e-load:
	HAIL_GUEST_LOAD="$${HAIL_GUEST_LOAD:-100}" go test -tags e2e ./test/e2e -run '^TestGuestBookingLoad$$' -count=1 -v -timeout 45m

# Kind only; needs `make up` and a warm tile cache. Cuts the kind nodes off
# from the internet, runs `make up`, `make e2e` and `make e2e-ui`, and always
# lifts the block.
e2e-offline:
	hack/offline-check.sh

# Samples a running install for SOAK_MINUTES (default 60) and judges restarts,
# trips, preflight and memory growth. Changes nothing.
soak:
	hack/soak.sh

spike-up:
	hack/spike/up.sh

spike-down:
	hack/spike/down.sh

spike-images:
	hack/spike/images.sh

spike-workloads:
	hack/spike/deploy-workloads.sh

spike-check:
	@status=0; \
	for f in hack/spike/check-*.sh; do \
		echo "== $$f =="; \
		"$$f" || status=1; \
	done; \
	exit $$status
