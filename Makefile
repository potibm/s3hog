REGISTRY ?= ghcr.io/potibm
IMAGE    ?= s3hog
TAG      ?= latest

.PHONY: build run test deps-update actions-update deps-update-all docker docker-build docker-push

build:
	go build -o bin/s3hog .

run:
	go run .

test:
	go test ./...

# update Go dependencies to latest compatible versions
deps-update:
	go get -u ./...
	go mod tidy

# update GitHub Actions to latest versions
actions-update:
	npx actions-up

# update all dependencies (Go + GitHub Actions)
deps-update-all: deps-update actions-update

docker: docker-build

docker-build:
	docker build -t $(REGISTRY)/$(IMAGE):$(TAG) .

docker-push: docker-build
	docker push $(REGISTRY)/$(IMAGE):$(TAG)

# convenience: push latest
docker-release:
	$(MAKE) docker-build TAG=latest
	$(MAKE) docker-push TAG=latest
