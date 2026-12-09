# دامنهٔ جاری دموی ۴۸ساعتهٔ ماتریکا

توسعه‌دهنده‌ها فرانت‌اند و API را روی دو دستگاه جدا اجرا می‌کنند. QA از دستگاه سوم و یک اتصال اینترنتی، اپلیکیشن را با مرورگر باز می‌کند. تیم در Dashboard وضعیت Node، Tunnel و Resource، زمان درخواست و نتیجهٔ دسترسی را می‌بیند. این سند دامنهٔ اجرایی پس از بازبینی [PR #2](https://github.com/matricateam/riton-hackathon-id-2026-preparing/pull/2) را ثبت می‌کند. [پروپوزال اولیه](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/proposal/matrica-hackathon-proposal.fa.html#n13) · [تصمیم دامنه و استقرار](adr/0004-demo-delivery.md)

## ترتیب تحویل و معیار پذیرش

| اولویت | قابلیت | شاهد مورد انتظار در دمو |
| --- | --- | --- |
| P0 | Tenant و Workspace | دو Tenant مستقل با عضویت و منابع جدا ساخته شوند. |
| P0 | Agent Registry | دو Node ثبت شوند و وضعیت اتصال و آمادگی Resource مستقل نمایش داده شود. لغو اعتبارنامه، اتصال فعال و اتصال مجدد Node مربوط را قطع کند. |
| P0 | Public Gateway و لینک زمان‌دار | QA بدون ثبت‌نام یا نصب Client، Host اپلیکیشن را با Public Preview Link باز کند. صفحه و API از دو Agent عبور کنند. پس از لغو یا انقضای لینک، درخواست بعدی رد شود. |
| P0 | Tenant Isolation | خواندن یا تغییر Resource، استفاده از Route و دریافت Event در Tenant دیگر رد شود. |
| P0 | Topology، Webhook و Inspector سبک | یک `POST` واقعی از شبکهٔ بیرونی به سرویس محلی برسد. Dashboard متد، وضعیت و زمان پاسخ را زنده نشان دهد. توقف API با Tunnel فعال از قطع Tunnel قابل تشخیص باشد. رخداد لغو در Audit ثبت شود. |
| پس از پایداری P0 | Private Access، Public Guest، File Transfer و Remote Terminal | مسیر خصوصی و Guest طبق قواعد زیر سنجیده شوند. یک انتقال مستقیم فایل و یک Terminal Session محدود اجرا و شروع و پایانشان در Audit ثبت شود. |
| Stretch | Remote Desktop | در صورت باقی‌ماندن ظرفیت، مشاهدهٔ زنده با رضایت میزبان و امکان قطع جلسه نمایش داده شود. کنترل تعاملی در معیار دمو قرار ندارد. |

## سه مدل Preview Access

| مدل | دسترسی به Endpoint | قاعده |
| --- | --- | --- |
| Public Preview Link | Host از اینترنت در دسترس است. | دسترسی محدود به Preview با اعتبار زمان‌دار و قابل لغو. QA می‌تواند بدون حساب یا Client از آن استفاده کند. در دمو این مجوز فقط Routeهای تعریف‌شده برای سناریوی QA را پوشش می‌دهد. |
| Public Guest | Host از اینترنت در دسترس است. | مالک Resource صریحاً انتشار آزاد را فعال می‌کند. |
| Private Access | Endpoint از شبکهٔ خصوصی قابل دسترسی است. | پس از ورود به شبکهٔ خصوصی، مجوز می‌تواند به تیم یا فرد محدود شود. درخواست بیرون شبکه و درخواست عضو بدون Policy معتبر رد می‌شوند. |

QA می‌تواند برای سناریوهای محافظت‌شده مثل دیگر اعضا با حساب خودش وارد شود. برای مسیر اصلی، Gateway لینک معتبر را به یک نشست مرورگر محدود به Host اپلیکیشن تبدیل می‌کند. Webhook مجوز کوتاه‌عمر جداگانه‌اش را از Path یا هدر اختصاصی می‌گیرد و به همان Resource و مسیر ثبت‌شده محدود است. توکن در متادیتا ثبت نمی‌شود. [Workflowهای دمو](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/workflows.md) · [قرارداد مسیر](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/data-flow.md)

اپلیکیشن یک Host دارد. `/` به فرانت‌اند و `/backend` به API می‌رود. Gateway پس از انتخاب Route و تصمیم Policy، پیشوند را در صورت نیاز برای API حذف می‌کند. ابزارهای P2P و Relay پشتیبانِ اتصال مستقیم در نقشهٔ بعد از هکاتون‌اند. Relay داخلی `frp/STCP` در صورت موفقیت آزمون Transport، در مسیر Reverse Tunnel دمو استفاده می‌شود.

## Realtime و کیفیت دمو

Dashboard پس از Snapshot اولیه، تغییرات را با SSE می‌گیرد. Inspector فقط متادیتای مجاز را از JetStream می‌خواند. تأخیر و خطای HTTP از سلامت اتصال و Telemetry مستقل نمایش داده می‌شوند. نرخ از‌دست‌رفتن بسته فقط در صورت داشتن Probe واقعی گزارش می‌شود. در آزمون دمو، قطع SSE و بازیابی، کند شدن مصرف‌کنندهٔ Inspector و قطع Collector نیز سنجیده می‌شوند. [Realtime](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0001-realtime-dashboard.md) · [Inspector](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/adr/0006-inspector-event-stream.md) · [Observability](https://github.com/matricateam/riton-hackathon-id-2026-preparing/blob/42e671d908b529808274c6310fbdc4958d143c72/docs/architecture/observability.md)

Enterprise و Automation در مرحلهٔ بعد توسعه می‌یابند. انتخاب شبکهٔ Private، جزئیات OS برای عملیات Remote، دامنه‌های واقعی و آستانه‌های آزمون بار در Issueهای اجرای مربوط ثبت می‌شوند. [سابقهٔ نقشهٔ راه در نوشن](https://app.notion.com/p/42b79cc1c32b81a580f4cac07634ad09)
