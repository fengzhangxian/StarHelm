# StarHelm Connect 托管中继部署说明

`starhelm-relay` 是无状态纯 Go 单二进制服务，不依赖外部数据库，支持通过 Caddy / Nginx 反向代理自动 HTTPS 单域名部署。

## 快速运行

```bash
# 编译 Linux 单二进制（零 CGO）
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o starhelm-relay ./cmd/starhelm-relay

# 启动（配合反向代理提供 HTTPS / WSS）
RELAY_ADDR=127.0.0.1:8080 \
RELAY_PUBLIC_URL=https://connect.starhelm.dev \
./starhelm-relay
```

## 常用环境变量

- `RELAY_ADDR`：监听地址（默认 `:8443`）
- `RELAY_PUBLIC_URL`：对外访问基址（如 `https://connect.starhelm.dev`）
- `RELAY_TLS_CERT` / `RELAY_TLS_KEY`：直出 TLS 时配置证书路径（走 Caddy/Nginx 反代时留空）
- `RELAY_SYNC_DATA_DIR`：可选加密盲信箱持久化目录（留空则保持纯内存无状态中继模式；配置后自动启用 `/v1/sync/spaces/...` 与管理台账号/审计持久化）
- `RELAY_ADMIN_ENABLED`：设为 `true` 显式启用内置运维管理台 `/admin`（配置了 `RELAY_ADMIN_USER`、`RELAY_ADMIN_PASSWORD`、`RELAY_ADMIN_ADDR` 或 `RELAY_ADMIN_TOKEN` 任一项也会自动启用）
- `RELAY_ADMIN_USER`：首次启动初始化超级管理员用户名（默认 `admin`）
- `RELAY_ADMIN_PASSWORD`：可选首次启动初始化超级管理员密码（不少于 8 位）；留空时首次启动自动生成 16 位强随机密码并打印一次性横幅，首次登录强制改密
- `RELAY_ADMIN_ADDR`：可选管理台独立监听地址（如 `127.0.0.1:8081`；留空则挂载在主服务 `/admin` 下，支持反向代理子路径如 `/starhelm-relay/admin/`）
- `RELAY_ADMIN_TOKEN`：可选兼容旧版无头 API 自动化调用 Token（Web 控制台已全面升级为用户名+密码+HttpOnly Session Cookie 与 RBAC 权限管理）
- `APNS_KEY_PATH` / `APNS_KEY_ID` / `APNS_TEAM_ID` / `APNS_BUNDLE_ID`：可选 iOS APNs 推送配置
- `FCM_SERVICE_ACCOUNT_PATH`（或 `-fcm-service-account` / `FCM_SERVICE_ACCOUNT_JSON`）：推荐 Android FCM HTTP v1 服务账号 JSON，自动签发并缓存 OAuth2 Bearer Token（无需手动刷新）
- `FCM_SERVER_URL` / `FCM_BEARER`：可选自定义 FCM HTTP v1 端点或静态 Bearer Token

## 健康探针

```bash
curl https://connect.starhelm.dev/healthz
```
