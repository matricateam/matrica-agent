# ADR-0005 — مرز Tenant، هویت Node و مسیریابی Application

**تصمیم فنی:** مالکیت Node در Tenant، تخصیص جدا به Workspace و Host در سطح Application.

**وضعیت سند:** در بازبینی.

## تصمیم

- کاربر یک پروفایل سبکِ متصل به OIDC دارد و می‌تواند در چند Tenant و Workspace عضویت مستقل داشته باشد. Tenant Context کاربر از عضویت معتبر سرور به دست می‌آید.
- هر Node یک Tenant مالک و یک Device Credential مستقل دارد. رابطهٔ `NodeWorkspaceBinding` جدا نگه‌داری می‌شود. در دمو فقط یک تخصیص فعال برای Node مجاز است. مدیریت چند تخصیص و چند Profile در یک نصب Agent در دامنهٔ بعد از هکاتون است. برای ثبت دستگاه در Tenant دیگر، یک Node و اعتبارنامهٔ مستقل لازم است.
- `ValidateDeviceCredential` به Gateway از هویت معتبر Node و Tenant و تخصیص جاری گزارش می‌دهد. `AuthorizeAndResolve` برای درخواست کاربر، Tenant و Workspace را از Application، عضویت یا Preview Session و Resource معتبر حل می‌کند. Policy و Binding برای مقصد بررسی می‌شوند. Tunnel فعال به Node وابسته است و Route مجاز از Workspace به دست می‌آید. Audit فیلدهای Tenant و Workspace را دارد.
- هر Application در Workspace یک Host دارد. Gateway قبل از Publish، تکرار پیشوند نرمال‌شده در همان Host را رد می‌کند. در Runtime، طولانی‌ترین پیشوند منطبق بر بخش‌های مسیر برنده است. در P0، فرانت‌اند مسیرهای رزروشده را صریح اعلام می‌کند. اگر `/api/auth` رزرو شده باشد و کاربر `/api` را برای API انتخاب کند، Gateway مسیر تحت تأثیر و پیشوندی مانند `/backend` را پیشنهاد می‌دهد. هم‌پوشانی `/` و `/backend` برای دمو عمدی است. `/hooks` برای ورودی Webhook و `/_matrica/preview` برای Redeem در Gateway رزرو می‌شوند. بررسی P0 از فهرست ثبت‌شده استفاده می‌کند و تغییر Route به تأیید کاربر وابسته است.
- Rewrite پس از تصمیم Policy انجام می‌شود و Query را به مقصد مجاز عبور می‌دهد. تنها الگوی Route در Inspector ثبت می‌شود. تغییر Host یا Route به ثبت دوبارهٔ Agent نیاز ندارد. سرویس با Navigation مستقل می‌تواند در Application با Host جدا باشد.

## شاهد پذیرش

دو Tenant با Workspace، Node و Application مستقل بسازید. دسترسی متقاطع به Resource، تغییر Binding، گزارش OTLP و Subscribe به Event را رد کنید. روی Host دمو ثابت کنید `/backend/orders` به API و `/backendish` به فرانت‌اند می‌رود. Route تکراری رد شود. لغو عضویت جریان Event را قطع کند و لغو Device Credential اتصال فعال و Reconnect همان Node را متوقف کند. [قرارداد Agent Enrollment](../architecture/agent-enrollment-protocol.md) · [Data Flow](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/data-flow.md)
