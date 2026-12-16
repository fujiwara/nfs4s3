.PHONY: clean test install dist

nfs4s3: go.* *.go
	go build -o $@ ./cmd/nfs4s3

clean:
	rm -rf nfs4s3 dist/

test:
	go test -v ./...

install:
	go install github.com/fujiwara/nfs4s3/cmd/nfs4s3

dist:
	goreleaser build --snapshot --clean
