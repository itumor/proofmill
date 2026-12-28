# larder

A small pantry tracker. The stock lives in a JSON file (`larder.json` in the
current directory).

    go run ./cmd/larder add rice 500 --unit g
    go run ./cmd/larder list

Run the tests with `go test ./...`.
