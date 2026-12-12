SHELL := /bin/bash

# Tools downloaded by hack scripts (istioctl, ko, ...) live in ./bin and are
# never installed globally.
export PATH := $(CURDIR)/bin:$(PATH)

.PHONY: test test-integration lint spike-up spike-down spike-images spike-workloads spike-check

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
