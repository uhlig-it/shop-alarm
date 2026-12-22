# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /shop-alarm .

# Distroless static: CA certificates included (outbound TLS).
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /shop-alarm /shop-alarm
EXPOSE 9101
ENTRYPOINT ["/shop-alarm"]
