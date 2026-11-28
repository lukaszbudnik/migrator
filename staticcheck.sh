#!/bin/bash

export PATH="$(go env GOPATH)/bin:$PATH"

if ! command -v staticcheck &> /dev/null; then
    go install honnef.co/go/tools/cmd/staticcheck@v0.7.0
fi

staticcheck ./...
