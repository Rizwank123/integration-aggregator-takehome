# Build stage.
FROM golang:1.25-alpine AS builder
WORKDIR /src
RUN apk add --no-cache git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /bin/aggregator ./cmd/aggregator

# Run stage.
FROM alpine:3.21
WORKDIR /app
RUN apk add --no-cache ca-certificates tzdata
COPY --from=builder /bin/aggregator /bin/aggregator
EXPOSE 8080
ENTRYPOINT ["/bin/aggregator"]
