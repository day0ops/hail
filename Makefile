SHELL := /bin/bash

# Tools downloaded by hack scripts (istioctl, ko, ...) live in ./bin and are
# never installed globally.
export PATH := $(CURDIR)/bin:$(PATH)

.PHONY: spike-up spike-down spike-check

spike-up:
	hack/spike/up.sh

spike-down:
	hack/spike/down.sh

spike-check:
	@status=0; \
	for f in hack/spike/check-*.sh; do \
		echo "== $$f =="; \
		"$$f" || status=1; \
	done; \
	exit $$status
