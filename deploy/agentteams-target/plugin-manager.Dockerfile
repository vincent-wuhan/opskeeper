# 中文说明：x86_64 目标机可访问的基础镜像；继续使用非 root 用户运行服务。
FROM golang:1.23-alpine AS build
WORKDIR /src
ENV GOPROXY=https://goproxy.cn,direct
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w" -o /out/plugin-manager ./cmd/plugin-manager

FROM golang:1.23-alpine
RUN apk add --no-cache ca-certificates && addgroup -S plugin && adduser -S plugin -G plugin
COPY --from=build /out/plugin-manager /usr/local/bin/plugin-manager
USER plugin:plugin
EXPOSE 8095
VOLUME ["/var/lib/agentteams-plugin-manager"]
ENTRYPOINT ["/usr/local/bin/plugin-manager"]
