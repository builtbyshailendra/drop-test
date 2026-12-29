# The helper pod. It holds nothing but Drop Test itself.
FROM --platform=$BUILDPLATFORM golang:1.27 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /drop-test .

FROM scratch
COPY --from=build /drop-test /drop-test
USER 65532
ENTRYPOINT ["/drop-test"]
