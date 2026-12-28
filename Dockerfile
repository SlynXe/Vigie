FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG TARGETVARIANT
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH GOARM=${TARGETVARIANT#v} go build -trimpath -ldflags="-s -w" -o /out/vigie .
RUN mkdir /out/data /out/docker && mkdir -m 777 /out/update

FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/vigie /vigie
COPY --from=build --chown=1000:1000 /out/data /data
COPY --from=build --chown=1000:1000 /out/docker /docker
COPY --from=build --chown=1000:1000 /out/update /update
USER 1000:1000
ENV VIGIE_DATA=/data VIGIE_ADDR=:8095
EXPOSE 8095
HEALTHCHECK --interval=60s --timeout=10s CMD ["/vigie", "healthcheck"]
ENTRYPOINT ["/vigie"]
CMD ["serve"]
