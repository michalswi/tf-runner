FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY main.go profiles.go projects.go summary.go vars.go ./
COPY web ./web
RUN CGO_ENABLED=0 go build -trimpath -o /tf-wrapper .

FROM hashicorp/terraform:1.17 AS terraform

FROM alpine:3.23
RUN apk add --no-cache ca-certificates git openssh-client && \
    addgroup -g 10001 runner &&     adduser -D -u 10001 -G runner runner && \
    mkdir -m 700 /home/runner/.tf-runner && chown runner:runner /home/runner/.tf-runner
COPY --from=terraform /bin/terraform /usr/local/bin/terraform
COPY --from=build /tf-wrapper /usr/local/bin/tf-wrapper
USER runner
WORKDIR /workspace
ENV TFWRAP_ADDR=0.0.0.0:8080
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/tf-wrapper"]
