# Matrica Agent

عامل لینوکسی ماتریکا با Go توسعه می‌یابد. اولین کار آن ثبت دستگاه، نگه‌داری اعتبارنامه و بازیابی همان Node پس از انقضا است. مالکیت Tenant و تخصیص Workspace را Control Plane تعیین می‌کند.

## شروع کار

- [معماری اجرایی Agent](docs/architecture/agent-runtime.md) مرز اجزا و مسیر آزمون را توضیح می‌دهد. برای ساخت و آزمون مدل نشست از ریشهٔ مخزن `go build ./...` و `go test ./...` را اجرا کنید.

- [جریان ثبت و بازیابی](docs/architecture/agent-enrollment.md) و [پروتکل و Fixtureهای نمونه](docs/architecture/agent-enrollment-protocol.md) رفتار مورد انتظار را توضیح می‌دهند.
- [دامنهٔ دمو](docs/scope.md) و [پشتهٔ فنی](docs/architecture/technology-stack.md) ترتیب تحویل و مرز Agent و Gateway را مشخص می‌کنند.
- [فرایند تیم](docs/development/process.md) و [راهنمای همکاری](AGENTS.md) برای برداشتن Issue و تحویل PR هستند.

## نسخهٔ مرجع

مستندات از [handoff در کامیت 42e671d](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/handoff/launch.md) منتقل شده‌اند. قرارداد HTTP/JSON و Fixtureهای اجرایی را [مخزن Control Plane](https://github.com/matricateam/matrica-control) در MAT-001 منتشر می‌کند. نسخهٔ handoff برای مرور طراحی و آماده‌سازی آزمون‌هاست. پیش از اتصال کلاینت به API، نسخهٔ منتشرشدهٔ قرارداد باید در MAT-003 ثبت شود.

## اعتبارسنجی بسته

از ریشهٔ مخزن آماده‌سازی، فرمان زیر را دو بار با مسیر checkout این مخزن اجرا کنید. در هر دو اجرا باید پیام `Matrica handoff verified` نمایش داده شود.

```sh
python handoff/bootstrap.py ../matrica-agent
```

از ریشهٔ مخزن Agent، قالب تغییرات شاخه را بررسی کنید.

```sh
git diff --check origin/main...HEAD
```
