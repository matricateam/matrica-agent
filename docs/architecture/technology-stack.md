# پشتهٔ فنی و سرویس‌های خودمیزبان ماتریکا

این سند پشتهٔ دموی ۴۸ساعته و شرط پذیرش هر انتخاب را ثبت می‌کند. معیارهای محصول در [دامنهٔ دمو](../scope.md) و نگاشت اجرا در [راهنمای راه‌اندازی](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/handoff/launch.md) آمده‌اند.

| حوزه | انتخاب | مسئولیت و مقصد |
| --- | --- | --- |
| Dashboard | TypeScript، React و Next.js | رابط در `matrica-dashboard` از API و Event Stream هم‌مبدأ با نشست صادرشده در `matrica-control` استفاده می‌کند. [استقرار Dashboard و Control Plane](../adr/0004-demo-delivery.md) استفاده از فایل‌های نمونهٔ فعلی تابع مقررات مسابقه است. |
| Control Plane | Go و `net/http` | Identity Profile، Membership، Node و Binding، مدیریت Application و Policy، Preview و SSE در `matrica-control`. |
| PostgreSQL و Migration | PostgreSQL روی Coolify، `pgxpool` و `goose` | Schema و Migration محصول متعلق به Control Plane است. [pgxpool](https://pkg.go.dev/github.com/jackc/pgx/v5/pgxpool) · [goose](https://pressly.github.io/goose/) |
| Identity Provider | Keycloak Community با OIDC | `go-oidc` و `golang.org/x/oauth2` نامزد اتصال‌اند. ورود انسانی در Keycloak و مجوز محصول در Control Plane است. [ADR-0002](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0002-keycloak-identity-provider.md) |
| Gateway | Go، `net/http` و `httputil.ReverseProxy` | انتخاب Host و Route، اعمال Policy و Rewrite، نشست‌های Tunnel، Inspector Producer و ورودی OTLP سازگاری v1 در `matrica-gateway`. [Go ReverseProxy](https://pkg.go.dev/net/http/httputil#ReverseProxy) |
| Agent | Go | Enrollment، هویت Node، اتصال خروجی، سلامت Resource و اجرای Sessionهای Remote در `matrica-agent`. |
| Tunnel اولیه | `frp/STCP` با Visitor در سمت Gateway | مشروط به Spike برای Device Credential، قطع Tunnel فعال و رد Reconnect پس از لغو. `frps` واسطهٔ Transport است. [frp STCP](https://gofrp.org/en/docs/features/stcp-sudp/) |
| Tunnel جایگزین | `coder/websocket` روی TLS همراه `yamux` | در صورت عدم موفقیت Spike، سمت Gateway و Agent از این آداپتور استفاده می‌کنند. [coder/websocket](https://pkg.go.dev/github.com/coder/websocket#NetConn) · [yamux](https://github.com/hashicorp/yamux/blob/master/spec.md) |
| Dashboard و Platform Approval | SSE | Control Plane رویدادهای مجاز Dashboard و Stream مستقل Pending Enrollment را ارائه می‌کند. Polling محدود فقط پشتیبان CLI در حالت headless است. [Realtime](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0001-realtime-dashboard.md) · [Enrollment](agent-enrollment-protocol.md) |
| Inspector | NATS JetStream | یک سرویس با Volume داخلی Coolify. Worker Gateway منتشر می‌کند و Control Plane مصرف و Replay مجاز را انجام می‌دهد. [ADR-0006](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0006-inspector-event-stream.md) |
| Observability | OTel SDK، OTLP، Collector، Prometheus، Tempo و Grafana | Instrumentation از ابتدا. در استقرار خصوصی، Agent با OTLP/HTTPS و mTLS مستقیم به Collector گزارش می‌دهد. [Agent #25](https://github.com/matricateam/matrica-agent/issues/25) پشتهٔ پایش مستقل است. [Observability](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/observability.md) |
| محیط اجرا | Coolify روی VPS و HTTPS برای Hostهای دمو | تنظیمات و سناریوی یکپارچگی در `matrica-demo`. زیردامنهٔ پویا در صورت نیاز با Wildcard TLS پوشش داده می‌شود. |

## مسیر Tunnel و مسیر Realtime

- Reverse Tunnel، ترافیک Gateway تا سرویس محلی را حمل می‌کند. frp در نسخه‌هایی مانند `v0.72.0` از پیاده‌سازی Yamux برای Multiplexing استفاده می‌کند. در گزینهٔ جایگزین، Yamux یکی از اجزای آداپتور ساخته‌شده با WebSocket است. [frp TCP Multiplexing](https://gofrp.org/en/docs/features/common/network/network/) · [استفاده از Yamux در frp](https://github.com/fatedier/frp/blob/v0.72.0/client/connector.go)
- SSE روی HTTPS برای انتشار Event به Dashboard یا اعلام وضعیت به Agent در Platform Approval است. Inspector از JetStream تغذیه می‌شود. این جریان‌ها جدا از Transport درخواست HTTP به Resource هستند. [Data Flow](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/data-flow.md)

Cache، Object Storage، Service Mesh و P2P با Relay پشتیبانِ محصول در بازهٔ بعد از هکاتون بررسی می‌شوند. نسخه‌های SDK و Container پس از Smoke Test در Lockfile، `go.mod` و تعریف استقرار مقصد ثبت می‌شوند.
