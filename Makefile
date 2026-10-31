PROTO_DIR   := gatewaypb
PROTO_FILES := $(wildcard $(PROTO_DIR)/*.proto)

# Find protoc plugins installed by go install.
export PATH := $(shell go env GOPATH)/bin:$(PATH)

.PHONY: tools proto clean-proto test

# protoc itself must be installed separately (macOS: brew install protobuf).
tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.6.2

proto:
	protoc --proto_path=$(PROTO_DIR) \
		--go_out=$(PROTO_DIR) --go_opt=paths=source_relative \
		--go-grpc_out=$(PROTO_DIR) --go-grpc_opt=paths=source_relative \
		$(PROTO_FILES)

clean-proto:
	rm -f $(PROTO_DIR)/*.pb.go

test:
	go test -race ./...
