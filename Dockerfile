FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY *.go ./
COPY web ./web
ARG VERSION=dev
ENV CGO_ENABLED=0
RUN go build -trimpath -ldflags "-s -w" -o /out/prusa-cam-control .

FROM gcr.io/distroless/static-debian12:nonroot
LABEL org.opencontainers.image.source="https://github.com/Semptic/prusa-cam-control" \
      org.opencontainers.image.description="Start/stop page, PrusaLink auto mode and Prusa Connect snapshots for a USB camera stream" \
      org.opencontainers.image.licenses="MIT"
COPY --from=build /out/prusa-cam-control /prusa-cam-control
EXPOSE 8080
ENTRYPOINT ["/prusa-cam-control"]
