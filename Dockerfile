# PveKube 镜像（多阶段构建：编译阶段带上工具链，运行阶段只剩二进制 + 静态页）
FROM golang:1.22-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/pvekube ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata
ENV TZ=Asia/Shanghai
WORKDIR /app
COPY --from=build /out/pvekube /app/pvekube
COPY web /app/web
RUN mkdir -p /app/data
EXPOSE 8080
VOLUME ["/app/data"]
ENTRYPOINT ["/app/pvekube"]
CMD ["-config", "/app/data/config.json"]
