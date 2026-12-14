build:
	CGO_ENABLED=0 go build -o dist/hive .

lint:
	@out=$$(gofmt -l $$(git ls-files '*.go' | xargs -r dirname | sort -u)); \
	  if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go vet ./...
	@if command -v golangci-lint >/dev/null 2>&1; then \
	  golangci-lint run; \
	else \
	  echo "note: golangci-lint absent, the errcheck/nilerr gate did not run"; \
	fi

test:
	go test ./... -count=1 -short -race

DOCKER ?= docker
MINSRV ?=

e2e-host:
	$(DOCKER) build -t hive-e2e-host e2e/host
	@$(DOCKER) container inspect hive-e2e-host >/dev/null 2>&1 || \
	  $(DOCKER) run -d --name hive-e2e-host --privileged --cgroupns=private \
	    --tmpfs /run --tmpfs /run/lock -v hive-e2e-docker:/var/lib/docker \
	    -v $(CURDIR):/src/hive:ro -v $(MINSRV):/src/minsrv:ro hive-e2e-host
	@for i in $$(seq 60); do \
	  s=$$($(DOCKER) exec hive-e2e-host systemctl is-system-running 2>/dev/null); \
	  case "$$s" in running|degraded) exit 0;; esac; sleep 1; done; \
	  echo "systemd did not come up"; exit 1
	$(DOCKER) exec -e ANSIBLE_ROLES_PATH=/src/minsrv/ansible/roles hive-e2e-host \
	  ansible-playbook -c local -i localhost, /src/hive/e2e/host.yml

clean:
	rm -f dist/*
	-rmdir dist
	-$(DOCKER) rm -f -v hive-e2e-host
	-$(DOCKER) volume rm hive-e2e-docker

.PHONY: build lint test clean e2e-host
