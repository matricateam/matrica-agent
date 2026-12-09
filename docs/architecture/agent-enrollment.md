# Agent Enrollment در ماتریکا

اپراتور Node را برای Workspace مشخص ثبت می‌کند. Control Plane، Tenant مالک و تخصیص Workspace را از مجوز و رکورد معتبر تعیین می‌کند. Agent برای همان Node اعتبارنامه می‌گیرد و Tunnel خروجی را برقرار می‌کند. Application و Host هنگام انتشار Resource انتخاب می‌شوند. [Sequence Diagram و قرارداد](agent-enrollment-protocol.md) · [مرز Tenant و Application](../adr/0005-tenant-node-application.md)

| ورودی | تجربهٔ اپراتور |
| --- | --- |
| Linux CLI با Enrollment Token | عضو مجاز از Dashboard توکن کوتاه‌عمر و یک‌بارمصرف می‌گیرد. Agent آن را با `JoinWithToken` مصرف می‌کند. |
| Local Setup UI · `serve web` | Agent موقتاً فقط روی `127.0.0.1` گوش می‌دهد. اپراتور در مرورگر همان دستگاه Enrollment Token را وارد می‌کند. پس از موفقیت یا پایان مهلت، صفحه بسته می‌شود. از همان `JoinWithToken` استفاده می‌کند. |
| Platform Approval | Agent یک درخواست Pending و Pairing Code می‌سازد. اپراتور در Dashboard، دستگاه و Workspace را تأیید می‌کند. ابتدا حالت headless با SSE و حالت manual تحویل می‌شوند. سپس browser با Loopback Redirect و Polling محدودِ پشتیبان headless اضافه می‌شوند. |

## هویت، اعتبار و بازیابی

- Keycloak هویت اپراتور انسانی را تأیید می‌کند. Control Plane نقش، Tenant و Workspace را بررسی می‌کند. Join و Claim هر دو `node_id`، `credential_id` و `credential_secret` را برمی‌گردانند.
- در دمو Device Credential تا ۷۲ ساعت معتبر است. لغو دستی در هر لحظه اعمال می‌شود. با انقضا یا لغو، اتصال فعال بسته و Reconnect رد می‌شود.
- پس از انقضا، اپراتور مجاز برای همان Node یک Recovery Token می‌گیرد. Agent آن را یک‌بار مصرف می‌کند و با همان `node_id` و Credential تازه برمی‌گردد. Node غیرفعال اول به اقدام مجاز اپراتور نیاز دارد. تمدید خودکار بعد از هکاتون بررسی می‌شود.

## شاهد پذیرش

1. Agent اول از طریق Linux CLI وارد شود. استفادهٔ دوباره یا بعد از انقضای Enrollment Token رد شود.
2. از مرورگری روی دستگاه دیگر، Platform Approval را تأیید کنید. SSE به همان درخواست Pending برسد و Claim با Proof درست انجام شود. حالت‌های دستی، Callback محلی و محدودیت Polling طبق ترتیب اجرا جدا آزموده شوند.
3. Tunnel یک Node را لغو کنید. Gateway قطع Tunnel همان Node و رد Reconnect را نشان دهد و Agent دیگر متصل بماند.
4. زمان اعتبار یک Credential آزمایشی را تمام کنید. اتصال قبلی بسته شود و Recovery Token کوتاه‌عمر همان Node را با Credential تازه برگرداند. استفادهٔ مجدد یا استفاده در Tenant دیگر رد شود.
