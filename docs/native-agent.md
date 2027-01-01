# انتشار و اجرای بومی Agent

| مقصد | معماری | حداقل محیط پشتیبانی‌شده |
| --- | --- | --- |
| Linux | amd64، arm64 | کرنل 5.4؛ برای سرویس کاربری، توزیع دارای systemd |
| Windows | amd64، arm64 | Windows 11؛ Windows Server 2022 روی amd64 |
| macOS | arm64 (Apple Silicon)، amd64 (Intel) | macOS 12 Monterey |
| Android | arm64 | Android 10، با نسخهٔ رسمی Termux و فضای خصوصی برنامه |

## دریافت و اعتبارسنجی

خروجی‌های خط فرمان و دسکتاپ، `BUILDINFO` و `SHA256SUMS` از یک checkout ساخته می‌شوند. گردش کار Native Agent روی PR ساخت را بررسی می‌کند. پس از ادغام، تگ نسخهٔ `vX.Y.Z` روی کامیت موردنظر انتشار GitHub را می‌سازد. برای ساخت محلی با Go 1.25.11، از checkout تمیز دستور `bash scripts/build-native.sh vX.Y.Z /path/outside/checkout` را اجرا کنید.

در Linux و Termux، فایل مقصد را در همان پوشهٔ `SHA256SUMS` بگذارید و `sha256sum --ignore-missing -c SHA256SUMS` را اجرا کنید. در PowerShell با `Get-FileHash -Algorithm SHA256 .\matrica-agent-vX.Y.Z-windows-amd64.exe` هش را بگیرید و با سطر همان فایل مقایسه کنید. خروجی `matrica-agent version` باید نسخه، SHA کامل کامیت و مقصد ساخت را نشان دهد.

## ثبت، بازیابی و دادهٔ پایدار

در همهٔ مقصدها ابتدا پوشهٔ داده را طبق بخش سیستم‌عامل بسازید. فرمان‌های زیر را با همان کاربر اجرا کنید و مسیر داده را در همهٔ فرمان‌ها ثابت نگه دارید.

```text
matrica-agent enroll --config-dir DIR --control https://control.example.test
matrica-agent status --config-dir DIR
matrica-agent run --config-dir DIR --gateway https://agent.example.test --resources DIR/resources.json
matrica-agent recover --config-dir DIR --control https://control.example.test
```

توکن ثبت یا بازیابی را هنگام پرسش ترمینال وارد کنید. برای بازیابی، ابتدا Agent را متوقف کنید و از داشبورد توکن همان Node را بگیرید. اگر دادهٔ قبلی از دست رفته است، شناسهٔ همان Node را با `--node` بدهید. هنگام ارتقا فقط فایل اجرایی را جایگزین کنید. پس از اجرا با `status` شناسهٔ محلی و در داشبورد اتصال همان دستگاه را بررسی کنید. فایل `credential.json` و محتوای آن را در مخزن، پوشهٔ اشتراکی یا شواهد آزمون نگذارید.

## برنامهٔ دسکتاپ Windows

نسخهٔ `windows-desktop-amd64.exe` یا `windows-desktop-arm64.exe` مناسب دستگاه را پس از بررسی SHA-256 باز کنید. برنامه با دوبار کلیک، همان رابط محلی فارسی و راست‌به‌چپِ مشترک با وب، Linux و macOS را داخل پنجرهٔ بومی مبتنی بر **Microsoft Edge WebView2** نمایش می‌دهد و روی سیستم‌هایی که WebView2 Runtime در دسترس نیست، به‌طور خودکار به باز کردن رابط در مرورگر پیش‌فرض همراه با System Tray برمی‌گردد. از همان مسیر پیش‌فرض رابط محلی و CLI استفاده می‌کند. برای دادهٔ موجود در مسیر اختصاصی، برنامه را یک بار با `--config-dir DIR` اجرا کنید یا همین آرگومان را در میان‌بر Windows بگذارید.

در پنجره می‌توانید پروفایل‌های محلی را مدیریت کنید، دستگاه را با توکن یک‌بارمصرف یا با **کد تطبیق (`headless`)** ثبت و بازیابی کنید، درخواست‌های سرویس داشبورد را آزمون و تأیید کنید، گزارش تشخیصی ببینید و Tunnel را شروع یا متوقف کنید. بستن پنجره (×) برنامه را در نوار وظیفه (System Tray) مخفی و فعال نگه می‌دارد؛ با کلیک روی آیکون Tray پنجره برمی‌گردد و با «خروج (Exit)» در رابط یا منوی راست‌کلیک Tray، ابتدا Tunnelهای فعال همان نشست به شکل تمیز متوقف می‌شوند و سپس برنامه بسته می‌شود. برای تأیید اتصال دستگاه، داشبورد را بررسی کنید.

## رابط مرورگر محلی Windows، Linux و macOS

برای اجرای رابط، در Linux و macOS فرمان `matrica-agent gui --config-dir DIR` و در Windows فرمان `.\matrica-agent.exe gui --config-dir DIR` را اجرا کنید. همان `DIR` نصب را بدهید. اگر مرورگر خودکار باز نشد، نشانی چاپ‌شده را در مرورگر همان دستگاه باز کنید. با `--no-browser` می‌توانید فقط نشانی را در ترمینال بگیرید.

در بخش ثبت، نشانی Control Plane را وارد کنید و یکی از دو روش **«ثبت با توکن»** (با توکن یک‌بارمصرف داشبورد) یا **«ثبت با کد تطبیق»** (تأیید کد هشت‌کاراکتری در داشبورد بدون نیاز به کپی توکن) را انتخاب کنید. برای بازیابی دستگاهی که دیگر اعتبار محلی ندارد، شناسهٔ Node را هم وارد کنید. سپس نشانی Gateway و در صورت نیاز مسیر فایل `resources.json` را بدهید و «شروع» را بزنید. «به‌روزرسانی وضعیت» نتیجهٔ عملیات را نشان می‌دهد. اتصال واقعی را در داشبورد بررسی کنید.

رابط به نشست ترمینال وابسته است. بستن برگهٔ مرورگر Agent را متوقف نمی‌کند. برای توقف از دکمهٔ «توقف» استفاده کنید و برای خروج از رابط در ترمینال `Ctrl+C` را بزنید. اجرای خودکار بعد از ورود یا بوت را طبق بخش سیستم‌عامل تنظیم کنید.

رابط از [فونت Estedad](https://github.com/aminabedi68/Estedad/tree/69e879f78a4a1c7c4594baf7da13ba1c9f65ffd3) همراه با [مجوز OFL](../cmd/matrica-agent/estedad-OFL.txt) استفاده می‌کند.

## Linux

فایل را با `install -Dm755 FILE "$HOME/.local/bin/matrica-agent"` نصب کنید. مسیر داده را با `install -d -m700 "$HOME/.config/matrica-agent"` بسازید و آن را برای `DIR` استفاده کنید. Agent فایل اعتبار را با دسترسی `0600` ذخیره می‌کند. اگر نصب قبلی از `XDG_CONFIG_HOME` یا مسیر صریح استفاده می‌کند، همان مسیر را حفظ کنید.

پس از ثبت و ذخیرهٔ `resources.json`، فایل زیر را در `~/.config/systemd/user/matrica-agent.service` بگذارید و نشانی Gateway را تغییر دهید. اگر مسیر داده متفاوت است، هر دو مسیر را در `ExecStart` تغییر دهید.

```ini
[Unit]
Description=Matrica Agent

[Service]
ExecStart=%h/.local/bin/matrica-agent run --gateway https://agent.example.test --config-dir %h/.config/matrica-agent --resources %h/.config/matrica-agent/resources.json

[Install]
WantedBy=default.target
```

`systemctl --user daemon-reload` و سپس `systemctl --user enable --now matrica-agent` را اجرا کنید. برای شروع پس از بوت و ادامهٔ اجرا بعد از خروج کاربر، در میزبان‌های مجاز `loginctl enable-linger "$USER"` را تنظیم کنید. از `systemctl --user stop matrica-agent` برای توقف، `restart` برای راه‌اندازی مجدد و `journalctl --user -u matrica-agent` برای بررسی اجرا استفاده کنید. برای ارتقا، سرویس را متوقف کنید، فایل اجرایی را جایگزین کنید و سرویس را شروع کنید.

## Windows

با همان حسابی که Agent را اجرا می‌کند، یک پوشهٔ اختصاصی روی NTFS زیر `%LOCALAPPDATA%\MatricaAgent` بسازید. فایل اجرایی را با نام `matrica-agent.exe` و داده را زیر `state` قرار دهید. پیش از ثبت، ACL پوشهٔ داده را تنظیم کنید تا فایل‌های تازه همان مجوز را به ارث ببرند.

```powershell
$root = Join-Path $env:LOCALAPPDATA 'MatricaAgent'
$state = Join-Path $root 'state'
New-Item -ItemType Directory -Force $state | Out-Null
$sid = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
icacls $state /grant:r "*${sid}:(OI)(CI)F" /inheritance:r
icacls $state
```

پیش از ادامه، موفقیت `icacls` و محدود بودن دسترسی را بررسی کنید. برای نصب موجود، مجوزهای صریح پوشه و فایل‌های موجود را هم بررسی کنید. با `& "$root\matrica-agent.exe" enroll --config-dir $state --control https://control.example.test` ثبت کنید و `resources.json` را زیر `$state` بگذارید.

در Task Scheduler یک Task با نام `Matrica Agent` برای همان حساب بسازید. Trigger را `At log on`، گزینهٔ امنیتی را `Run only when user is logged on` و Program را مسیر کامل فایل اجرایی بگذارید. Arguments را با مسیرهای کامل و نقل‌قول بنویسید.

```text
run --gateway https://agent.example.test --config-dir "C:\Users\USER\AppData\Local\MatricaAgent\state" --resources "C:\Users\USER\AppData\Local\MatricaAgent\state\resources.json"
```

در Settings محدودیت زمان اجرا را بردارید و اجرای هم‌زمان را روی `Do not start a new instance` بگذارید. در دستگاه باتری‌دار شرایط برق Task را متناسب با اجرای دمو تنظیم کنید. `Start-ScheduledTask -TaskName 'Matrica Agent'` اجرا را آغاز می‌کند و `Stop-ScheduledTask -TaskName 'Matrica Agent'` آن را متوقف می‌کند. برای راه‌اندازی مجدد یا ارتقا، پس از توقف کامل Task، در صورت ارتقا فایل اجرایی را جایگزین کنید و Task را دوباره شروع کنید.

## macOS

برای پنجرهٔ مستقل، بستهٔ `macos-desktop-arm64.zip` روی Apple Silicon یا `macos-desktop-amd64.zip` روی Intel را بگیرید. پس از تطبیق SHA-256 بسته با `SHA256SUMS`، آن را باز کنید و `Matrica Agent.app` را در Finder اجرا کنید. چون بستهٔ فعلی امضای ad-hoc دارد، در اولین اجرا ممکن است Gatekeeper آن را مسدود کند؛ در این حالت روی `Matrica Agent.app` راست‌کلیک کرده و `Open` را بزنید یا پیش از اجرا فرمان `xattr -dr com.apple.quarantine "/path/to/Matrica Agent.app"` را اجرا کنید. پنجره از همان رابط محلی فارسی برای مدیریت پروفایل، ثبت، بازیابی و کنترل تونل استفاده می‌کند. پس از شروع تونل، «به‌روزرسانی وضعیت» را بزنید تا درخواست‌های سرویس از داشبورد را ببینید. مقصد را آزمون کنید و همان مقصد آزموده‌شده را تأیید کنید، یا درخواست را رد کنید. با «خروج»، بستن پنجره یا زدن `⌘Q`، تونل همان نشست و برنامه بسته می‌شوند.

برای ساخت بستهٔ آزمایشی، در checkout تمیز روی macOS دارای Xcode Command Line Tools دستور `bash scripts/build-macos-app.sh vX.Y.Z /path/outside/checkout` را اجرا کنید. گردش ساخت فعلی بسته را با امضای ad-hoc می‌سازد. توزیع عمومی با Developer ID و notarization به تنظیم جداگانه نیاز دارد.

برای اجرای خط فرمان، خروجی `darwin-arm64` یا `darwin-amd64` را بگیرید و SHA-256 را بررسی کنید. نمونه برای Apple Silicon است:

```bash
shasum -a 256 matrica-agent-vX.Y.Z-darwin-arm64
mkdir -p "$HOME/.local/bin"
install -m 755 matrica-agent-vX.Y.Z-darwin-arm64 "$HOME/.local/bin/matrica-agent"
"$HOME/.local/bin/matrica-agent" version
"$HOME/.local/bin/matrica-agent" gui
```

فرمان CLI با `gui` رابط را در مرورگر پیش‌فرض باز می‌کند. CLI و برنامهٔ دسکتاپ از `~/.config/matrica-agent` یا مسیر تعیین‌شده با `XDG_CONFIG_HOME` استفاده می‌کنند. اگر نصب قبلی مسیر اختصاصی دارد، همان مسیر را با `--config-dir` بدهید. برای باز کردن یک پروفایل مشخص، `--profile PROFILE_ID` را به آرگومان‌های اجرا اضافه کنید. برای اجرای یک نمونهٔ تازه از برنامهٔ دسکتاپ با مسیر اختصاصی (بدون تداخل با نمونهٔ در حال اجرا) از `open -n -a '/path/to/Matrica Agent.app' --args --config-dir DIR` یا اجرای مستقیم `'/path/to/Matrica Agent.app/Contents/MacOS/matrica-agent' --config-dir DIR` استفاده کنید.

## Android

در [Termux رسمی](https://github.com/termux/termux-app#installation)، با `uname -m` معماری `aarch64` را بررسی کنید. فایل Android را به فضای خصوصی Termux منتقل و با `install -Dm755 FILE "$HOME/bin/matrica-agent"` نصب کنید. با `install -d -m700 "$HOME/.config/matrica-agent"` پوشهٔ داده را بسازید و همان مسیر را برای همهٔ فرمان‌ها بدهید. اعتبار و فایل اجرایی را در حافظهٔ مشترک Android قرار ندهید. حذف برنامه یا پاک کردن دادهٔ Termux این مسیر را حذف می‌کند و بازیابی همان Node لازم می‌شود.

برای اجرای مداوم در بازهٔ دمو، `termux-wake-lock` را اجرا کنید، محدودیت باتری Termux را طبق تنظیمات دستگاه بردارید و Agent را در یک نشست فعال Termux اجرا کنید. Android و سازندهٔ دستگاه می‌توانند با وجود wake lock پردازه را هنگام فشار منابع یا توقف اجباری ببندند. این مسیر پس از reboot به باز کردن Termux و اجرای دوبارهٔ فرمان نیاز دارد. برای توقف `Ctrl+C` و سپس `termux-wake-unlock` را اجرا کنید. برای راه‌اندازی مجدد یا ارتقا، پس از توقف، در صورت ارتقا فقط فایل اجرایی را جایگزین کنید و پس از گرفتن wake lock فرمان `run` را دوباره اجرا کنید.

## پذیرش روی دستگاه واقعی

روی هر دستگاه، در یک نشست جداگانه سرویس آزمایشی `python -u -m http.server 8080 --bind 127.0.0.1 --directory qa-empty` را اجرا کنید. ابتدا پوشهٔ `qa-empty` را بسازید و دو فایل با نام‌های یکتا مانند `qa-linux-RUN-before.txt` و `qa-linux-RUN-after.txt` در آن بگذارید. در Termux می‌توان Python را با `pkg install python` نصب کرد.

1. در داشبورد محیط آزمایش یک Resource و مسیر اپ عمومی برای همان Node تعریف کنید. `resources.json` را طبق [راهنمای Tunnel](../README.md#اجرای-tunnel) با شناسهٔ همان Resource، نشانی `http://127.0.0.1:8080` و در صورت نیاز `health_path` برابر `/` تنظیم کنید.
2. Agent را اجرا کنید، اتصال Node را در داشبورد ببینید و از URL عمومی اپ با HTTPS فایل `before` را بخواهید. کد `200` در پاسخ و نام فایل را در لاگ سرویس محلی ثبت کنید.
3. Agent را با روش همان سیستم‌عامل متوقف کنید و با همان پوشهٔ داده دوباره اجرا کنید. اتصال مجدد همان `node_id` را در داشبورد تأیید کنید و درخواست HTTPS فایل `after` را بفرستید. کد `200` و نام فایل دوم را از لاگ محلی ثبت کنید.
4. روی Android در طول آزمون یک بار صفحه را قفل کنید و با درخواست آزمایشی دیگری وضعیت تونل را در مدت اجرای موردنیاز دمو بررسی کنید. مدل دستگاه، تنظیم باتری و مدت قفل صفحه را ثبت کنید.

برای هر سکو این جدول را همراه با پیوند لاگ‌های پاک‌سازی‌شده تکمیل کنید. نام یکتای فایل، شناسهٔ درخواست در لاگ محلی است.

| OS و نسخه / معماری | Agent نسخه / SHA / SHA256 | نسخهٔ Gateway و Control | UTC اجرا و راه‌اندازی مجدد | node_id پیش / پس | HTTP و شناسهٔ درخواست پیش / پس | پیوند شواهد |
| --- | --- | --- | --- | --- | --- | --- |
| Linux | | | | | | |
| Windows | | | | | | |
| macOS | | | | | | |
| Android | | | | | | |

شواهد را به [Agent #19](https://github.com/matricateam/matrica-agent/issues/19) و [Infra #9](https://github.com/matricateam/matrica-infra/issues/9) پیوند دهید.

## آزمون مقصد و اتصال دوباره

در تأیید محلی سرویس پنل، اگر مسیر سلامت را خالی بگذارید، دکمهٔ آزمایش یک درخواست GET به `/` همان مقصد می‌فرستد. پاسخ `2xx` برای موفقیت لازم است. این آزمون، سنجش دوره‌ای را فعال نمی‌کند و وضعیت سلامت بدون مسیر `unknown` می‌ماند. برای گزارش آمادگی مداوم، مسیر مشخصی مانند `/health` یا `/` وارد کنید و دوباره آزمایش کنید.

اگر تلاش اتصال به تونل هیچ پاسخ HTTP نگیرد، فاصلهٔ انتظار از حدود یک ثانیه شروع می‌شود و به حداکثر پنج ثانیه می‌رسد. زمان برقراری ارتباط و انتظار پاسخ به این فاصله اضافه می‌شود. در صورت دریافت پاسخ از Gateway، فاصلهٔ افزایشی قبلی و مهلت `Retry-After` سرور رعایت می‌شوند.
