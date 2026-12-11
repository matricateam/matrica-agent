# ADR-0003 — OpenTelemetry از ابتدای پیاده‌سازی

> بند مسیر OTLP ایجنت برای استقرار خصوصی در تصمیم جدید بازبینی شده است. [معماری اتصال خصوصی ایجنت](../architecture/private-telemetry.md)

**تصمیم فنی پیشنهادی:** OpenTelemetry از ابتدا و پشتهٔ مستقل Collector، Prometheus، Tempo و Grafana روی Coolify.

**وضعیت سند:** در بازبینی.

## زمینه

وقتی QA یک Resource را باز می‌کند، تیم باید بتواند تأخیر یا خطا را به تصمیم Policy، Gateway، Tunnel یا سرویس محلی نسبت دهد. در دموی دو دستگاه، قطع API باید از قطع Tunnel قابل تشخیص باشد.

## تصمیم

- Control Plane، Gateway و Agent از اولین برش اجرایی با OpenTelemetry برای عملیات اصلی Instrument می‌شوند. سرویس‌ها Trace Context را در قراردادهای داخلیِ پشتیبانی‌شده منتقل می‌کنند و Metrics و Traces را از مسیر OTLP تحویل می‌دهند.
- Metric Labelها از مقادیر محدود انتخاب می‌شوند. Token، Device Credential، هدرهای احراز هویت و محتوای درخواست وارد Telemetry نمی‌شوند. در استقرار سازگار v1، Agent با OTLP/HTTPS از Endpoint اختصاصی احرازشده روی Gateway به Collector داخلی می‌رسد. در استقرار خصوصی جدید، Agent مستقیماً با mTLS به ورودی اختصاصی Node در Collector متصل می‌شود.
- Audit و وضعیت قابل مشاهده در Dashboard از مسیر دادهٔ محصول در Control Plane، PostgreSQL و SSE تأمین می‌شوند. خرابی Collector یا Trace Sampling شرط ثبت Audit یا عبور درخواست به Resource را تغییر نمی‌دهد.

## استقرار دمو

Collector، Prometheus، Tempo و Grafana در پشتهٔ جدا روی Coolify اجرا می‌شوند. سرویس‌های اصلی مستقل بالا می‌آیند. Logهای ساخت‌یافته در خروجی فرایند یا Container می‌مانند و Loki در صورت نیاز تیم به جست‌وجوی متمرکز بررسی می‌شود. تیم Trace و Metrics اتصال را در Grafana می‌بیند. [طرح Observability](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/observability.md) · [OpenTelemetry برای Go](https://opentelemetry.io/docs/languages/go/)

## شاهد پذیرش

یک درخواست واقعی QA، Span تصمیم دسترسی و عبور از Gateway تا Agent را در Trace قابل مشاهده نشان دهد. توقف API با Tunnel فعال از قطع Tunnel متمایز باشد. تیم قطع Collector را نیز آزمایش کند و ادامهٔ درخواست، Audit و Realtime Dashboard را ببیند. مقادیر نگه‌داری و نسخهٔ سرویس‌ها پس از آزمون استقرار ثبت می‌شوند.
