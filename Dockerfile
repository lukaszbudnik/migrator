FROM --platform=$BUILDPLATFORM golang:1.26-alpine3.22 AS builder

LABEL org.opencontainers.image.authors="Łukasz Budnik <lukasz.budnik@gmail.com>"

ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /go/migrator
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG GIT_REF
ARG GIT_SHA
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
  go build -buildvcs=false -ldflags "-X main.GitSha=${GIT_SHA} -X main.GitRef=${GIT_REF}" -o /go/migrator/migrator .

FROM alpine:3.25

LABEL org.opencontainers.image.authors="Łukasz Budnik <lukasz.budnik@gmail.com>"

COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /go/migrator/migrator /bin/migrator

VOLUME ["/data"]

# copy and register entrypoint script
COPY docker-entrypoint.sh /
ENTRYPOINT ["/docker-entrypoint.sh"]

EXPOSE 8080
