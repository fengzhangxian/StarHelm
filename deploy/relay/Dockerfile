FROM golang:1.24-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY internal/connectproto ./internal/connectproto
COPY internal/domain ./internal/domain
COPY internal/relay ./internal/relay
COPY cmd/starhelm-relay ./cmd/starhelm-relay
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/starhelm-relay ./cmd/starhelm-relay

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/starhelm-relay /usr/local/bin/starhelm-relay
ENV RELAY_ADDR=:8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/starhelm-relay"]
