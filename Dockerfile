FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
COPY fluxlog/ fluxlog/
COPY mcpflux/ mcpflux/
COPY examples/hello/ examples/hello/
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /hello ./examples/hello

FROM scratch
COPY --from=build /hello /hello
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/hello"]
CMD ["-addr=:8080", "-drain=5s"]
