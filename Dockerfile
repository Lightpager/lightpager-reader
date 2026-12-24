FROM --platform=$BUILDPLATFORM public.ecr.aws/docker/library/golang:1.27.5@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb AS build
WORKDIR /src
COPY . .
ARG TARGETARCH
# Without a proxy for modules the build fails as soon as the program imports more than the standard library and the package runs.
RUN GOPROXY=off CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/clusterreader .

# This one program and the certificate authorities that it trusts, and no shell.
FROM scratch
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /out/clusterreader /bin/clusterreader
USER 10001:10001
CMD ["/bin/clusterreader"]
