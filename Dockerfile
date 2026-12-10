FROM registry.ci.openshift.org/openshift/release:rhel-9-release-golang-1.25-openshift-5.0 AS builder
ENV GOFLAGS=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/hcp-perf ./cmd/hcp-perf

FROM registry.access.redhat.com/ubi9/ubi-minimal:latest
COPY --from=builder /out/hcp-perf /usr/local/bin/hcp-perf
USER 1001
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/hcp-perf"]
CMD ["serve"]
