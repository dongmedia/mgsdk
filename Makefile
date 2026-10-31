PROTO_DIR   := protobuf
PROTO_FILES := $(wildcard $(PROTO_DIR)/*.proto)

# go install 로 설치된 protoc 플러그인을 찾을 수 있도록
export PATH := $(shell go env GOPATH)/bin:$(PATH)

.PHONY: tools proto clean-proto test

# protoc 자체는 별도 설치 필요 (macOS: brew install protobuf)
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
	go test ./...
