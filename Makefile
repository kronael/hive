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
MINSRV ?= ../minsrv
RUN ?= .

e2e-host:
	$(DOCKER) build -t hive-e2e-host e2e/host
	@want="$(CURDIR) $(abspath $(MINSRV)) $$($(DOCKER) image inspect -f '{{.Id}}' hive-e2e-host)"; \
	have=$$($(DOCKER) container inspect -f '{{index .Config.Labels "hive.e2e"}}' hive-e2e-host 2>/dev/null); \
	if [ "$$have" != "$$want" ]; then \
	  $(DOCKER) rm -f -v hive-e2e-host && \
	  $(DOCKER) run -d --name hive-e2e-host --label "hive.e2e=$$want" \
	    --privileged --cgroupns=private --stop-timeout 120 \
	    --sysctl net.ipv4.ip_forward=0 \
	    --add-host hive.test:127.0.0.1 --add-host hello.hive.test:127.0.0.1 \
	    --add-host hello2.hive.test:127.0.0.1 \
	    --tmpfs /run --tmpfs /run/lock -v hive-e2e-docker:/var/lib/docker \
	    -v $(CURDIR):/src/hive:ro -v $(abspath $(MINSRV)):/src/minsrv:ro hive-e2e-host; \
	fi
	@for i in $$(seq 90); do \
	  [ "$$($(DOCKER) exec hive-e2e-host systemctl is-system-running 2>/dev/null)" = running ] && exit 0; \
	  sleep 1; done; \
	  echo "systemd did not reach running"; exit 1
	$(DOCKER) exec -e ANSIBLE_ROLES_PATH=/src/minsrv/ansible/roles hive-e2e-host \
	  ansible-playbook -c local -i localhost, /src/hive/e2e/host.yml

e2e-box: build e2e-host
	$(DOCKER) exec -e ANSIBLE_ROLES_PATH=/src/minsrv/ansible/roles hive-e2e-host \
	  ansible-playbook -c local -i localhost, /src/hive/e2e/box.yml

test-e2e: e2e-host e2e-box
	CGO_ENABLED=0 go test -c -o dist/e2e.test .
	CGO_ENABLED=0 go test -c -o dist/job.test ./job
	$(DOCKER) exec hive-e2e-host /src/hive/dist/job.test -test.v -test.timeout 30m -test.run TestDocker
	$(DOCKER) exec -w /src/hive hive-e2e-host /src/hive/dist/e2e.test -test.v -test.timeout 30m -test.run '$(RUN)'
	$(DOCKER) cp hive-e2e-host:/srv/data/hive/caddy/caddy/pki/authorities/local/root.crt dist/caddy-root.crt
	curl -sf --cacert dist/caddy-root.crt \
	  --resolve hello.hive.test:443:$$($(DOCKER) inspect -f '{{.NetworkSettings.IPAddress}}' hive-e2e-host) \
	  https://hello.hive.test/

clean:
	rm -f dist/*
	rmdir --ignore-fail-on-non-empty dist 2>/dev/null || true
	$(DOCKER) rm -f -v hive-e2e-host
	$(DOCKER) volume rm -f hive-e2e-docker

.PHONY: build lint test clean e2e-host e2e-box test-e2e
