# Matrica Agent

عامل ماتریکا با Go توسعه می‌یابد. اولین کار آن ثبت دستگاه، نگه‌داری اعتبارنامه و بازیابی همان Node پس از انقضا است. مالکیت Tenant و تخصیص Workspace را Control Plane تعیین می‌کند.

## شروع کار

- [انتشار، نصب و پذیرش اجرای بومی](docs/native-agent.md) برای Linux، Windows، macOS و Android.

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

توکن‌ها فقط از ورودی استاندارد خوانده می‌شوند تا در فهرست پردازه‌ها و تاریخچهٔ Shell نمانند. در ترمینال لینوکس، ورودی بدون نمایش (echo) خوانده می‌شود. در بازیابی، Node ذخیره‌شده مرجع است و `--node` فقط وقتی لازم است که اعتباری ذخیره نشده باشد. هر پوشهٔ تنظیمات در هر لحظه فقط یک ثبت یا بازیابی را می‌پذیرد. Agent تغییرمسیر HTTP را دنبال نمی‌کند تا توکن به مقصد دیگری نرود. پوشهٔ پیش‌فرض داده `$XDG_CONFIG_HOME/matrica-agent` یا `~/.config/matrica-agent` است. نشانی Control Plane باید HTTPS باشد؛ فقط نشانی loopback برای Mock محلی با HTTP پذیرفته می‌شود.

وقتی اعتبار محلی وجود دارد، `enroll` پیام «این دستگاه قبلاً ثبت شده است» را نمایش می‌دهد و توکن را برای اعتبارسنجی به Control Plane نمی‌فرستد. برای دریافت اعتبار تازهٔ همان Node، `recover` را اجرا کنید. پیام‌های توکن مصرف‌شده، منقضی یا نامعتبر هنگام ثبت در پوشهٔ بدون اعتبار نمایش داده می‌شوند.

## پروفایل‌های محلی و ارتقا

CLI و رابط گرافیکی از یک پوشهٔ داده استفاده می‌کنند. در رابط (مرورگری و دسکتاپ Windows/macOS)، برای یک اتصال جدا «ساخت پروفایل» را بزنید و ثبت دستگاه را با توکن یا با «ثبت با کد تطبیق» (`headless`) جداگانه انجام دهید. اجرای برنامه به‌تنهایی پروفایل یا Node تازه نمی‌سازد. پروفایل با نام خودش در فهرست می‌ماند. نشانی‌های Control و Gateway، مسیر فایل Resource و ترجیح اتصال را می‌توان از رابط یا CLI تغییر داد. ترجیح اتصال خودکار در این نسخه ذخیره می‌شود و شروع اتصال از فرمان `run` یا دکمهٔ «شروع» انجام می‌شود.

```sh
./matrica-agent profile create --name Orders --control https://control.example.test --gateway https://agent.example.test
./matrica-agent profile list
./matrica-agent enroll --profile PROFILE_ID
./matrica-agent run --profile PROFILE_ID
./matrica-agent profile delete --profile PROFILE_ID --local-only
```

برای پوشهٔ دادهٔ سفارشی، `--config-dir DIR` را در هر فرمان و در رابط گرافیکی یکسان بدهید. بدون `--profile`، فرمان‌های ثبت، اجرا و وضعیت از پروفایل پیش‌فرض سازگار با نصب قدیمی استفاده می‌کنند. `--resources FILE` برای همان اجرا بر مسیر ذخیره‌شده مقدم است. اگر مسیر جداگانه‌ای تنظیم نشده باشد، Agent فایل `resources.json` کنار دادهٔ پروفایل را می‌خواند.

در ارتقا، اعتبار قدیمی و شناسهٔ محلیِ پروفایل مهاجرت‌یافته با یک جایگزینی اتمیک ثبت می‌شوند. فایل `resources.json` در جای خود می‌ماند. نسخهٔ Windows از DPAPI با محدودهٔ کاربر استفاده می‌کند. در Linux، در صورت دسترسی به Secret Service از طریق `secret-tool` و `dbus-send`، کلید محافظ اعتبار در مخزن امن نشست قرار می‌گیرد. در محیط‌هایی مانند Termux که این خدمت در دسترس نیست، اعتبار در فایل `0600` داخل پوشهٔ `0700` می‌ماند.

برای اجرای نسخهٔ قبلی با دادهٔ مهاجرت‌یافته، `matrica-agent profile rollback --config-dir DIR --to NEW_DIR` را اجرا کنید. فایل‌های سازگار با نسخهٔ قبل در یک پوشهٔ تازه و محدود به کاربر نوشته می‌شوند و نصب فعلی دست‌نخورده می‌ماند. نسخهٔ قبلی را با `--config-dir NEW_DIR` اجرا کنید. فایل اعتبار در خروجی بازگشت از قالب قدیمی استفاده می‌کند. پس از پایان استفاده از نسخهٔ قبلی، پوشهٔ بازگشت را حذف کنید.

«حذف محلی» تنظیمات و اعتبار همان پروفایل را روی این دستگاه حذف می‌کند. فایل Resource مستقل از پروفایل مدیریت می‌شود و می‌تواند در چند پروفایل یا با گزینهٔ `--resources` استفاده شود. بازیابی، اعتبار همان Node را عوض می‌کند و لغو دسترسی سرور از داشبورد انجام می‌شود.

## آزمون با Mock قرارداد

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

`run` اعتبار را از همان پوشهٔ `enroll` و `recover` می‌خواند. اگر هنگام ثبت `--config-dir` داده‌اید، همان پوشه را برای اجرا هم بدهید. نشانی HTTPS درگاه را می‌توانید از طریق `MATRICA_GATEWAY_URL` تنظیم کنید. برای اجرای Tunnel بدون Resource محلی وقتی پروفایل فایل Resource دارد، `--resources ""` را بدهید. پس از انقضا یا لغو اعتبار، `recover` و سپس `run` را اجرا کنید.

## اجرای کانتینری روی میزبان لینوکسی Resource

Agent با Docker Engine و Docker Compose v2 روی میزبان Resource اجرا می‌شود. تصویر هیچ پورتی منتشر نمی‌کند و برای ثبت یا بازیابی به Control Plane و برای اجرای Tunnel به میزبان اختصاصی HTTPS در Gateway وصل می‌شود. مسیر استقرار Agent خارج از Dokploy است. [راهنمای مشترک استقرار](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/main/docs/deployment/docker-and-dokploy.md) · [matrica-infra#9](https://github.com/matricateam/matrica-infra/issues/9)

### ساخت تصویر نسخه‌دار

در checkout تمیز روی معماری میزبان دمو اجرا کنید. نمونه برای `linux/amd64` است و برای ARM64 مقدار را به `linux/arm64` تغییر دهید.

```sh
sha=$(git rev-parse HEAD)
version="sha-$(git rev-parse --short=12 HEAD)"
docker build --pull --no-cache --platform linux/amd64 \
  --build-arg "GIT_SHA=$sha" --build-arg "APP_VERSION=$version" \
  -t "matrica-agent:$version" .
docker image inspect "matrica-agent:$version" \
  --format '{{.Id}} {{.Os}}/{{.Architecture}} {{index .Config.Labels "org.opencontainers.image.revision"}}'
```

اگر پراکسی ساخت به مرجع اعتماد داخلی نیاز دارد، گزینهٔ `--secret id=build_ca,src=/path/to/ca-bundle.pem` را به فرمان ساخت اضافه کنید. BuildKit این فایل را فقط هنگام دریافت ماژول‌ها در دسترس قرار می‌دهد.

### ثبت، بازیابی و نگه‌داری اعتبار

`cp .env.agent.example .env.agent` را اجرا کنید و `MATRICA_AGENT_IMAGE` را روی تگ ساخته‌شده یا Digest رجیستری بگذارید. `MATRICA_CONTROL_URL` مبدأ HTTPS کنترل‌پلین و `MATRICA_GATEWAY_URL` مبدأ HTTPS میزبان اختصاصی Agent در Gateway است. در `MATRICA_AGENT_RESOURCES_FILE` مسیر فایل JSON را مشخص کنید و فایل را پیش از اجرای Compose بسازید. برای ثبت اولیه بدون Resource، محتوای فایل می‌تواند `[]` باشد. فایل توسط UID کانتینر `10001` باید خواندنی باشد و فقط شامل شناسه، نشانی محلی و مسیر آمادگی Resource است.

```sh
docker compose --env-file .env.agent -f compose.agent.yaml run --rm -i agent enroll
docker compose --env-file .env.agent -f compose.agent.yaml run --rm -i agent enroll --approval headless
docker compose --env-file .env.agent -f compose.agent.yaml run --rm -i agent recover
docker compose --env-file .env.agent -f compose.agent.yaml run --rm agent status
```

یکی از حالت‌های `enroll` را انتخاب کنید و توکن را در ترمینال تعاملی وارد کنید. برای بازیابی هنگام خالی بودن Volume، شناسهٔ همان Node را با `recover --node NODE_ID` بدهید. توکن‌ها را فقط از ورودی استاندارد وارد کنید و آن‌ها را در فایل env، آرگومان فرمان یا لاگ قرار ندهید.

Volume با نام `matrica-agent_agent-config` روی `XDG_CONFIG_HOME=/var/lib/matrica` سوار می‌شود. Docker مالکیت مسیر آماده‌شده در تصویر را به Volume تازه منتقل می‌کند. Agent با UID/GID برابر `10001:10001` اجرا می‌شود و فایل `/var/lib/matrica/matrica-agent/credential.json` را با مجوز `0600` در پوشهٔ `0700` نگه می‌دارد. نام پروژه و Volume را در نسخه‌های بعدی ثابت نگه دارید و برای حفظ داده در توقف از `docker compose down` بدون `-v` استفاده کنید. اگر Volume از نسخهٔ دیگری بازیابی شده است، پیش از اجرا مالکیت و مجوزها را با همین مقادیر تطبیق دهید.

### شبکه، اجرای مداوم و آمادگی

در حالت پیش‌فرض `bridge`، Resource روی رابط قابل دسترس از پل Docker گوش می‌دهد. اگر Resource از نشانی `host-gateway` در دسترس است، نشانی را در فایل JSON مثلاً `http://host.docker.internal:8080` بگذارید. دسترسی پورت Resource را با bind مناسب و قواعد میزبان به شبکهٔ موردنیاز محدود کنید.

در Docker بدون root ممکن است `host-gateway` به پل داخل فضای شبکهٔ Docker اشاره کند. اگر Resource روی آن نشانی در دسترس نیست، آن را به یک نشانی خصوصی میزبان که از کانتینر قابل دسترس است bind کنید و همان نشانی را در فایل JSON بگذارید. برای نمونه اگر Resource روی `192.168.1.10:8080` گوش می‌دهد، مقدار `url` برابر `http://192.168.1.10:8080` است و `MATRICA_AGENT_NETWORK_MODE` روی `bridge` می‌ماند. پیش از آزمون Gateway، از داخل کانتینر Agent مسیر `health_path` را روی همان نشانی بررسی کنید.

اگر Resource فقط روی loopback میزبان لینوکسی گوش می‌دهد و امکان bind روی رابط پل وجود ندارد، `MATRICA_AGENT_NETWORK_MODE=host` را در `.env.agent` قرار دهید و نشانی Resource را مثلاً `http://127.0.0.1:8080` بگذارید. این استثنا جداسازی شبکهٔ کانتینر از میزبان را حذف می‌کند و باید در شواهد استقرار ثبت شود. روی Docker Engine بدون root، حالت `host` تابع فضای شبکهٔ daemon است و دسترسی به loopback واقعی میزبان باید جداگانه تأیید شود.

```sh
docker compose --env-file .env.agent -f compose.agent.yaml up -d agent
docker compose --env-file .env.agent -f compose.agent.yaml ps agent
```

فرمان Compose، `matrica-agent run --resources /etc/matrica/resources.json` را اجرا می‌کند. `run` برای قطع گذرای شبکه خودش دوباره تلاش می‌کند. سیاست `restart: "no"` اجازه می‌دهد رد قطعی اعتبار، انقضا یا جایگزینی نشست باعث تکرار خودکار درخواست نشود. پس از بازیابی یا راه‌اندازی مجدد میزبان، با `up -d agent` آن را دوباره اجرا کنید.

`status` فقط وجود و اعتبار زمانی اعتبارنامهٔ محلی را بررسی می‌کند. Agent ورودی HTTP سلامت ندارد. برای آمادگی Resource، `health_path` را روی یک مسیر سبک تنظیم کنید. پاسخ `2xx` به‌عنوان `ready` از Tunnel به Gateway گزارش می‌شود و Resource بدون مسیر سنجش `unknown` است. برای بررسی عملی از همان فضای شبکه، می‌توانید در کانتینر `wget` را روی نشانی و مسیر واقعی Resource اجرا کنید. سپس با یک مسیر Preview مجاز در Gateway، پاسخ شناخته‌شدهٔ Resource را بگیرید تا برقراری Tunnel و عبور درخواست تأیید شود. [آزمون Gateway و Agent](https://github.com/matricateam/matrica-gateway/issues/13)

برای بررسی پایداری، `status` را اجرا کنید و شناسهٔ Node را یادداشت کنید. سپس Agent را با `up -d --force-recreate agent` جایگزین کنید، دوباره `status` بگیرید و همان آزمون Gateway را تکرار کنید. شناسهٔ Node باید یکسان بماند و درخواست Gateway باید دوباره به Resource برسد. در Issue تنها SHA، تگ یا Digest تصویر، معماری، نتیجهٔ آزمون و وضعیت استقرار را ثبت کنید و اعتبارنامه و توکن Preview را از شواهد حذف کنید.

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
