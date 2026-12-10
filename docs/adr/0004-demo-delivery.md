# ADR-0004 — دامنهٔ اجرایی، مخزن‌ها و استقرار دمو

**تصمیم فنی:** تحویل Public Preview و Webhook در P0، پنج مخزن، Go و Coolify روی VPS.

**وضعیت سند:** در بازبینی.

## زمینه

پروپوزال اولیه Public Gateway را در P0 گذاشت. برنامهٔ آماده‌سازی بعدی Private Access شبکه‌ای را جلو انداخت و Remote Operations را گسترش داد. تیم به یک مسیر قابل اثبات در ۴۸ ساعت نیاز دارد که QA از یک شبکهٔ بیرونی بتواند صفحه و API محلی را آزمایش کند. [خط پایهٔ پروپوزال](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/proposal/matrica-hackathon-proposal.fa.html#n13)

## تصمیم و پیامد

- P0 با Public Preview Link زمان‌دار و قابل لغو، QA بدون نصب و ثبت‌نام، و Webhook آزمایشی اجرا می‌شود. Private Access، Public Guest، File Transfer و Terminal بعد از پایداری P0 می‌آیند. Remote Desktop در صورت ظرفیت است. [معیارهای دمو](../scope.md)
- Control Plane و Gateway با Go ساخته می‌شوند. Control Plane و مرجع قراردادهای مشترک در `matrica-control` قرار می‌گیرند. رابط Dashboard در `matrica-dashboard` توسعه می‌یابد. Gateway و Agent به‌ترتیب در `matrica-gateway` و `matrica-agent` قرار دارند و `matrica-demo` محیط اجرا و آزمون یکپارچگی را نگه می‌دارد. جدایی مخزن‌ها به Coding Agent اجازه می‌دهد هر جزء را با قرارداد نسخه‌دار و Fixture مستقل توسعه دهد. [انتقال](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/handoff/launch.md)
- سرویس‌های مرکزی روی Coolify و یک VPS اجرا می‌شوند. Agentها روی دستگاه‌های توسعه‌دهنده‌ها می‌مانند. برای Hostهای ثابت HTTPS تنظیم می‌شود. زیردامنه‌های پویا در صورت نیاز با Wildcard TLS مناسب پوشش داده می‌شوند.
- مرورگر برای Dashboard، API مدیریت و SSE از یک مبدأ HTTPS استفاده می‌کند. پراکسی Coolify مسیر رابط را به `matrica-dashboard` و ورود، Callback، API و SSE را به `matrica-control` هدایت می‌کند. Control Plane تنها کلاینت OIDC محصول است، Authorization Code و PKCE را اجرا می‌کند و نشست مرورگر را با کوکی `Secure`، `HttpOnly` و محدود به میزبان مدیریت برقرار می‌کند. Dashboard برای API و `EventSource` از URL نسبی و همان نشست استفاده می‌کند. میزبان عمومی Preview و Webhook از مسیر Gateway ارائه می‌شود. `MAT-001` قرارداد نسخه‌دار ورودی و نشست را ثبت می‌کند. `MAT-009` این مسیریابی را روی Coolify می‌آزماید. [ورود با Keycloak](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0002-keycloak-identity-provider.md) · [Realtime](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0001-realtime-dashboard.md)
- گزینهٔ اول Reverse Tunnel، `frp/STCP` با Visitor در سمت Gateway است. تیم تحویل Device Credential ماتریکا به آداپتور، لغو، قطع Tunnel فعال و رد Reconnect را در Spike اثبات می‌کند. اگر `frp/STCP` معیارها را برآورده نکرد، `WebSocket + yamux` جایگزین می‌شود. این انتخاب از SSE و از مدل دسترسی Public یا Private مستقل است. [پشتهٔ فنی](../architecture/technology-stack.md)
- JetStream برای Inspector در دمو استفاده می‌شود. Cache، Object Storage، Service Mesh و P2P با Relay پشتیبانِ محصول به بعد از هکاتون می‌مانند. انتقال فایل دمو از طریق Session مجاز مستقیم به دستگاه مقصد انجام می‌شود.

## شاهد پذیرش

یک QA از شبکهٔ بیرونی با مرورگر به فرانت‌اند و API روی دو دستگاه برسد. یک Webhook واقعی در Inspector ظاهر شود. لغو، Tenant Isolation و تغییر وضعیت Tunnel به‌صورت عملی آزموده شوند. روی نشانی HTTPS مدیریت، ورود و Callback، API و SSE را با همان نشست بررسی کنید. دسترسی به Workspace دیگر باید رد شود. لغو عضویت جریان فعال را قطع کند و اتصال مجدد بدون مجوز رد شود. بعد از قطع موقت، Dashboard دارای مجوز باید با Snapshot سازگار به وضعیت جاری برگردد. راه‌اندازی هر مخزن با قراردادها، Issueهای همان مقصد و یک Project مشترک قابل تکرار باشد.
