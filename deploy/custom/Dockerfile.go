FROM golang:1.26-bookworm AS builder
ARG MODULE
ARG TARGET
WORKDIR /source
COPY extensions/$MODULE/ ./
RUN CGO_ENABLED=0 go build -trimpath -mod=readonly -o /service ./$TARGET
FROM scratch
COPY --from=builder /service /service
USER 65532:65532
ENTRYPOINT ["/service"]
