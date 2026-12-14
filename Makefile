SHELL := /bin/bash

# Tools downloaded by hack scripts (istioctl, ko, ...) live in ./bin and are
# never installed globally.
export PATH := $(CURDIR)/bin:$(PATH)

.PHONY: test test-integration lint image-osrm image-places-data images up down e2e spike-up spike-down spike-images spike-workloads spike-check

test:
	go test ./...

# Runs the testcontainers-backed integration suite. Ryuk (the resource
# reaper) doesn't run under podman, so it's disabled; and testcontainers'
# default Docker socket path isn't where podman puts its socket, so
# DOCKER_HOST is pointed at the podman machine's socket when podman is
# available and DOCKER_HOST isn't already set. Packages run one at a time
# (-p 1): parallel containers collide on podman's port forwarding. -count=1
# because results depend on the containers, not just the code.
test-integration:
	docker_host="$$DOCKER_HOST"; \
	if [ -z "$$docker_host" ] && command -v podman >/dev/null 2>&1; then \
		docker_host="unix://$$(podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}')"; \
	fi; \
	TESTCONTAINERS_RYUK_DISABLED=true DOCKER_HOST="$$docker_host" go test -p 1 -count=1 -tags integration ./...

lint:
	golangci-lint run ./...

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
		--build-arg SF_BBOX="$$SF_BBOX" \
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
		--build-arg SF_BBOX="$$SF_BBOX" \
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

# Needs `make up`; drives the deployed ride loop through the kgateway ingress.
# -timeout comfortably exceeds twice the combined worst-case bound of both
# tests (see rideDeadline/outageFollowBudget in test/e2e/ride_test.go), so a
# real hang still fails through a bounded internal wait (and its own
# t.Cleanup) rather than go test's own timeout killing the process first.
e2e:
	go test -tags e2e ./test/e2e/... -count=1 -v -timeout 90m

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
