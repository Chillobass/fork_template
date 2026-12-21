ifneq (,$(wildcard .env))
include .env
export
endif

OPENAPI_SPEC   := contracts/openapi/trip-service.openapi.yaml
OAPI_CONFIG    := internal/generated/oapi-codegen.yaml
PROTO_ROOT     := contracts/proto
PROTOC         ?= protoc
PUSH_GO_IMPORT := github.com/Chillobass/fork_template/internal/generated/push/v1
MIGRATIONS_DIR := migrations
BIN            := bin/trip-service

GOOSE := go tool goose -dir $(MIGRATIONS_DIR) postgres "$(DATABASE_URL)"

.PHONY: generate generate-proto migrate migrate-down migrate-reset migrate-status build run test test-integration lint

generate: generate-proto
	go tool oapi-codegen -config $(OAPI_CONFIG) $(OPENAPI_SPEC)
	go generate ./internal/...

generate-proto:
	@set -e; temp_dir=$$(mktemp -d); trap 'rm -rf "$$temp_dir"' EXIT; \
	go build -o "$$temp_dir/protoc-gen-go" google.golang.org/protobuf/cmd/protoc-gen-go; \
	go build -o "$$temp_dir/protoc-gen-go-grpc" google.golang.org/grpc/cmd/protoc-gen-go-grpc; \
	PATH="$$temp_dir:$$PATH" $(PROTOC) -I $(PROTO_ROOT) \
		--go_out=internal/generated --go_opt=paths=source_relative --go_opt=Mpush/v1/push.proto=$(PUSH_GO_IMPORT) \
		--go-grpc_out=internal/generated --go-grpc_opt=paths=source_relative --go-grpc_opt=Mpush/v1/push.proto=$(PUSH_GO_IMPORT) \
		$(PROTO_ROOT)/trip/v1/trip_service.proto $(PROTO_ROOT)/push/v1/push.proto

migrate:
	$(GOOSE) up

migrate-down:
	$(GOOSE) down

migrate-reset:
	$(GOOSE) reset

migrate-status:
	$(GOOSE) status

build:
	go build -o $(BIN) ./cmd/trip-service

run: build
	./$(BIN)

test:
	go test -race -cover ./...

test-integration:
	go test -race -tags=integration -count=1 ./internal/repository/trip ./internal/consumer/tripcommands

lint:
	golangci-lint run ./...
