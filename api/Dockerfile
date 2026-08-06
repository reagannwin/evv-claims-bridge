# Build
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/server ./cmd/server
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fixtureserver ./cmd/fixtureserver

# Run — distroless-style: no shell, non-root, nothing to pivot into.
FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata && adduser -D -u 10001 evv
COPY --from=build /out/server /usr/local/bin/server
COPY --from=build /out/fixtureserver /usr/local/bin/fixtureserver
USER evv
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/server"]
