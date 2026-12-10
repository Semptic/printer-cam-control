FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web ./web
ARG VERSION=dev
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags "-s -w" -o /out/printer-cam-control .

FROM alpine:3.21
RUN apk add --no-cache ffmpeg && adduser -D -u 65532 nonroot
LABEL org.opencontainers.image.source="https://github.com/Semptic/printer-cam-control" \
      org.opencontainers.image.description="Start/stop page, PrusaLink auto mode, Prusa Connect snapshots, YouTube live stream and timelapse recordings for a USB camera stream" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/printer-cam-control /printer-cam-control
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/printer-cam-control"]
