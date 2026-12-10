# Matrica Agent

عامل لینوکسی ماتریکا با Go توسعه می‌یابد. اولین کار آن ثبت دستگاه، نگه‌داری اعتبارنامه و بازیابی همان Node پس از انقضا است. مالکیت Tenant و تخصیص Workspace را Control Plane تعیین می‌کند.

## شروع کار

- [معماری اجرایی Agent](docs/architecture/agent-runtime.md) مرز اجزا و مسیر آزمون را توضیح می‌دهد. برای ساخت و آزمون مدل نشست از ریشهٔ مخزن `go build ./...` و `go test ./...` را اجرا کنید.

## ثبت و بازیابی دستگاه

```sh
go build -o matrica-agent ./cmd/matrica-agent
export MATRICA_CONTROL_URL=https://control.example.test
./matrica-agent enroll                      # توکن ثبت از ورودی استاندارد خوانده می‌شود
./matrica-agent enroll --approval headless  # کد تطبیق را در داشبورد تأیید کنید
./matrica-agent enroll --approval manual    # پس از تأیید، توکن تکمیل را وارد کنید
./matrica-agent recover                     # توکن بازیابی همان Node را وارد کنید
./matrica-agent status
```

توکن‌ها فقط از ورودی استاندارد خوانده می‌شوند تا در فهرست پردازه‌ها و تاریخچهٔ Shell نمانند. در ترمینال لینوکس، ورودی بدون نمایش (echo) خوانده می‌شود. در بازیابی، Node ذخیره‌شده مرجع است و `--node` فقط وقتی لازم است که اعتباری ذخیره نشده باشد. هر پوشهٔ تنظیمات در هر لحظه فقط یک ثبت یا بازیابی را می‌پذیرد. Agent تغییرمسیر HTTP را دنبال نمی‌کند تا توکن به مقصد دیگری نرود. اعتبار Node در `$XDG_CONFIG_HOME/matrica-agent/credential.json` (یا `~/.config/matrica-agent`) با دسترسی `0600` در پوشهٔ `0700` ذخیره می‌شود. نشانی Control Plane باید HTTPS باشد؛ فقط نشانی loopback برای Mock محلی با HTTP پذیرفته می‌شود.

وقتی اعتبار محلی وجود دارد، `enroll` پیام «این دستگاه قبلاً ثبت شده است» را نمایش می‌دهد و توکن را برای اعتبارسنجی به Control Plane نمی‌فرستد. برای دریافت اعتبار تازهٔ همان Node، `recover` را اجرا کنید. پیام‌های توکن مصرف‌شده، منقضی یا نامعتبر هنگام ثبت در پوشهٔ بدون اعتبار نمایش داده می‌شوند.

### آزمون با Mock قرارداد

آزمون‌های ثبت و بازیابی در `cmd/matrica-agent` با Mock رسمی تگ `contracts/v1.0.0` (کامیت `815851ac66a1d4a56a8a588ce8e6d5ab4a98ae56`) اجرا می‌شوند و به `MATRICA_CONTRACTS_DIR` نیاز دارند.

```sh
git clone --branch contracts/v1.0.0 https://github.com/matricateam/matrica-control.git matrica-control-contracts
MATRICA_CONTRACTS_DIR=$PWD/matrica-control-contracts/contracts/v1 go test ./cmd/matrica-agent -run Mock -v
```

- [جریان ثبت و بازیابی](docs/architecture/agent-enrollment.md) و [پروتکل و Fixtureهای نمونه](docs/architecture/agent-enrollment-protocol.md) رفتار مورد انتظار را توضیح می‌دهند.
- [دامنهٔ دمو](docs/scope.md) و [پشتهٔ فنی](docs/architecture/technology-stack.md) ترتیب تحویل و مرز Agent و Gateway را مشخص می‌کنند.
- [فرایند تیم](docs/development/process.md) و [راهنمای همکاری](AGENTS.md) برای برداشتن Issue و تحویل PR هستند.

## اجرای Tunnel

پس از ثبت دستگاه، شناسه و نشانی محلی هر Resource را در `resources.json` وارد کنید. شناسه باید با Resource تخصیص‌یافته در Gateway یکی باشد. `health_path` اختیاری است و وضعیت Resource بدون آن `unknown` گزارش می‌شود.

```json
[
  {"id": "res_api_01", "url": "http://127.0.0.1:8080", "health_path": "/ready"}
]
```

```sh
./matrica-agent run --gateway https://agent.example.test --resources resources.json
```

`run` اعتبار را از همان پوشهٔ `enroll` و `recover` می‌خواند. اگر هنگام ثبت `--config-dir` داده‌اید، همان پوشه را برای اجرا هم بدهید. نشانی HTTPS درگاه را می‌توانید از طریق `MATRICA_GATEWAY_URL` تنظیم کنید. برای اجرای Tunnel بدون Resource محلی، `--resources` را حذف کنید. پس از انقضا یا لغو اعتبار، `recover` و سپس `run` را اجرا کنید.

## نسخهٔ مرجع

مستندات از [handoff در کامیت 42e671d](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/handoff/launch.md) منتقل شده‌اند. قرارداد HTTP/JSON و Fixtureهای اجرایی را [مخزن Control Plane](https://github.com/matricateam/matrica-control) در MAT-001 منتشر می‌کند. نسخهٔ handoff برای مرور طراحی و آماده‌سازی آزمون‌هاست. کلاینت Agent روی تگ `contracts/v1.0.0` پین شده است.

## اعتبارسنجی بسته

از ریشهٔ مخزن آماده‌سازی، فرمان زیر را دو بار با مسیر checkout این مخزن اجرا کنید. در هر دو اجرا باید پیام `Matrica handoff verified` نمایش داده شود.

```sh
python handoff/bootstrap.py ../matrica-agent
```

از ریشهٔ مخزن Agent، قالب تغییرات شاخه را بررسی کنید.

```sh
git diff --check origin/main...HEAD
```
