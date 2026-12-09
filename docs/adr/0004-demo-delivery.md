# ADR-0004 — دامنهٔ اجرایی، مخزن‌ها و استقرار دمو

**تصمیم فنی:** تحویل Public Preview و Webhook در P0، چهار مخزن، Go و Coolify روی VPS.

**وضعیت سند:** در بازبینی.

## زمینه

پروپوزال اولیه Public Gateway را در P0 گذاشت. برنامهٔ آماده‌سازی بعدی Private Access شبکه‌ای را جلو انداخت و Remote Operations را گسترش داد. تیم به یک مسیر قابل اثبات در ۴۸ ساعت نیاز دارد که QA از یک شبکهٔ بیرونی بتواند صفحه و API محلی را آزمایش کند. [خط پایهٔ پروپوزال](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/7cada3484e5fb5d09d11fd8bd2c6966d807a9f46/proposal/matrica-hackathon-proposal.fa.html#n13)

## تصمیم و پیامد

- P0 با Public Preview Link زمان‌دار و قابل لغو، QA بدون نصب و ثبت‌نام، و Webhook آزمایشی اجرا می‌شود. Private Access، Public Guest، File Transfer و Terminal بعد از پایداری P0 می‌آیند. Remote Desktop در صورت ظرفیت است. [معیارهای دمو](../scope.md)
- Control Plane و Gateway با Go ساخته می‌شوند. Dashboard و Control Plane در `matrica-control` قرار می‌گیرند. سه مقصد دیگر `matrica-gateway`، `matrica-agent` و `matrica-demo` هستند. جدایی مخزن‌ها به Coding Agent اجازه می‌دهد هر جزء را با قرارداد نسخه‌دار و Fixture مستقل توسعه دهد. [انتقال](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/7cada3484e5fb5d09d11fd8bd2c6966d807a9f46/handoff/launch.md)
- سرویس‌های مرکزی روی Coolify و یک VPS اجرا می‌شوند. Agentها روی دستگاه‌های توسعه‌دهنده‌ها می‌مانند. برای Hostهای ثابت HTTPS تنظیم می‌شود. زیردامنه‌های پویا در صورت نیاز با Wildcard TLS مناسب پوشش داده می‌شوند.
- گزینهٔ اول Reverse Tunnel، `frp/STCP` با Visitor در سمت Gateway است. تیم تحویل Device Credential ماتریکا به آداپتور، لغو، قطع Tunnel فعال و رد Reconnect را در Spike اثبات می‌کند. اگر `frp/STCP` معیارها را برآورده نکرد، `WebSocket + yamux` جایگزین می‌شود. این انتخاب از SSE و از مدل دسترسی Public یا Private مستقل است. [پشتهٔ فنی](../architecture/technology-stack.md)
- JetStream برای Inspector در دمو استفاده می‌شود. Cache، Object Storage، Service Mesh و P2P با Relay پشتیبانِ محصول به بعد از هکاتون می‌مانند. انتقال فایل دمو از طریق Session مجاز مستقیم به دستگاه مقصد انجام می‌شود.

## شاهد پذیرش

یک QA از شبکهٔ بیرونی با مرورگر به فرانت‌اند و API روی دو دستگاه برسد. یک Webhook واقعی در Inspector ظاهر شود. لغو، Tenant Isolation و تغییر وضعیت Tunnel به‌صورت عملی آزموده شوند. راه‌اندازی هر مخزن با قراردادها، Issueهای همان مقصد و یک Project مشترک قابل تکرار باشد.
