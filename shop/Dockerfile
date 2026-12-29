FROM golang:1.27 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -o /shop ./shop

FROM scratch
COPY --from=build /shop /shop
USER 65532
ENTRYPOINT ["/shop"]
