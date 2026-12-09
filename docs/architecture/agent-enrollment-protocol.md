# Sequence Diagram و قرارداد Agent Enrollment

[نمای کلی Agent Enrollment](agent-enrollment.md) ورودی‌ها و شاهد پذیرش را توضیح می‌دهد. این سند قرارداد نسخهٔ دمو را برای شناسهٔ دستگاه، Token، Credential، دادهٔ ثبت‌شده و اتصال Tunnel ثبت می‌کند. نمونه‌ها آزمایشی‌اند و توان آداپتور باید در Spike اثبات شود. [مدل Tenant و Node](../adr/0005-tenant-node-application.md)

## ثبت با Enrollment Token

CLI و Local Setup UI از یک جریان استفاده می‌کنند. Workspace از رکورد Token و Tenant از Workspace معتبر به دست می‌آید. ساخت Node، تخصیص Workspace، ثبت Credential و مصرف Token اتمیک انجام می‌شوند.

```mermaid
sequenceDiagram
    actor U as عضو تیم
    participant D as Dashboard
    participant C as Control Plane
    participant A as Agent
    participant P as PostgreSQL
    U->>D: درخواست ثبت دستگاه در ws_demo_01
    D->>C: IssueEnrollmentToken
    C->>C: بررسی عضویت و اختیار Workspace
    C->>P: ثبت HMAC توکن و مهلت
    C-->>D: Enrollment Token
    U->>A: ورود Token در CLI یا Local Setup UI
    A->>C: JoinWithToken به همراه hostname و os
    alt توکن در مهلت و در وضعیت issued
        C->>P: Consume token, insert Node + Binding + Device Credential
        P-->>C: Commit
        C-->>A: node_id + credential_id + credential_secret
    else توکن نامعتبر یا منقضی یا مصرف شده
        C-->>A: ثبت رد شد
    end
```

تغییر شرطی `issued → consumed` در تراکنش، رقابت دو درخواست را حل می‌کند. عملیات فقط در صورت تأیید تغییر وضعیت و Commit موفق، Credential خام تحویل می‌دهد. اطلاعات سیستم و hostname برای نمایش‌اند و از آن‌ها هویت Node استخراج نمی‌شود. [PostgreSQL UPDATE](https://www.postgresql.org/docs/current/sql-update.html)

## ثبت با Platform Approval

Pairing Code برای تطبیق انسانی در Dashboard است. Claim Proof یک مقدار مستقل است که Agent نگه می‌دارد. Completion Token فقط در حالت manual، پس از تأیید اپراتور، برای ادامهٔ همان درخواست صادر می‌شود.

```mermaid
sequenceDiagram
    actor U as عضو تیم
    participant A as Agent CLI
    participant D as Dashboard / Browser
    participant C as Control Plane
    participant P as PostgreSQL

    A->>C: StartEnrollment به همراه hostname و os
    C->>C: محدودیت نرخ IP و سقف Pending
    C->>P: ثبت Pending و HMAC کد و Claim Proof و مهلت
    C-->>A: enrollment_id + pairing_code + claim_proof
    A-->>U: ECRZ-VFDV
    opt Headless SSE
        A->>C: Subscribe to status with enrollment_id + claim_proof
        C-->>A: Current status
    end
    U->>D: تطبیق دستگاه و انتخاب Workspace
    D->>C: ApproveEnrollment با Session کاربر و Pairing Code
    C->>C: نرمال سازی کد و بررسی اختیار کاربر و حدود نرخ
    C->>P: Pending to approved in the chosen Workspace
    alt headless
        C-->>A: SSE approved
    else manual
        C-->>D: One-time Completion Token
        U->>A: ورود Completion Token در همان CLI
    else browser
        C-->>D: Callback محدود به Loopback همان دستگاه
        D-->>A: Redirect با state همان درخواست
    end
    A->>C: ClaimEnrollment با Claim Proof و در حالت manual توکن تکمیل
    alt درخواست approved و در مهلت
        C->>P: Consume approval and token, insert Node + Binding + Credential
        P-->>C: Commit
        C-->>A: node_id + credential_id + credential_secret
    else Proof نامعتبر یا درخواست منقضی یا مصرف شده
        C-->>A: نتیجه ثبت
    end
```

- **Rate limit.** روی `StartEnrollment` محدودیت نرخ IP و سقف درخواست‌های Pending در Control Plane اعمال می‌شود. درخواست‌های Pending کوتاه‌عمرند و پس از انقضا در سقف فعال شمرده نمی‌شوند. روی `ApproveEnrollment` هم تلاش‌ها محدود می‌شوند. سقف‌های دمو بعد از تمرین شبکهٔ مشترک تنظیم می‌شوند.
- **نرمال‌سازی.** ابتدا فاصلهٔ ابتدا و انتها حذف می‌شود. فقط هشت نویسه از الفبای `ABCDEFGHJKLMNPQRSTUVWXYZ23456789`، با یک خط تیرهٔ اختیاری در میانه، پذیرفته می‌شود. نمونه‌های `ECRZ-VFDV`، `ecrz-vfdv` و `ECRZVFDV` به `ECRZ-VFDV` می‌رسند. HMAC روی همین مقدار محاسبه می‌شود.
- **headless.** SSE با `enrollment_id` و Claim Proof روی HTTPS و پس از اعتبارسنجی، فقط وضعیت همان درخواست را می‌رساند. اگر Stream قطع شود، Agent با Reconnect وضعیت فعلی را می‌بیند. Polling پشتیبان فقط وقتی SSE برقرار نمی‌شود آغاز می‌شود. فاصلهٔ اولیهٔ پیشنهادی پنج ثانیه است و `Retry-After` سرور رعایت می‌شود.
- **manual.** اپراتور مجاز بعد از تأیید می‌تواند برای همان درخواست و Workspace یک Completion Token کوتاه‌عمر و یک‌بارمصرف بگیرد. Claim Proof قبلی همچنان لازم است. مصرف Completion Token و مصرف درخواست approved در یک تراکنش انجام می‌شوند. موازی‌شدن حالت‌ها فقط یک Claim موفق ایجاد می‌کند.
- **browser.** Agent یک پورت آزاد موقت روی `127.0.0.1` می‌گیرد. مقصد Callback با مسیر ثابت و یک `state` تصادفی برای همان درخواست ثبت می‌شوند. Control Plane مقصد را به IP Loopback همان جریان محدود می‌کند. Callback پس از تطبیق `state` فقط علامت تکمیل است. Claim Proof و Device Credential در URL قرار نمی‌گیرند. پس از پایان یا انقضا، Listener بسته می‌شود.
- ابتدا headless با SSE و manual تحویل می‌شوند. browser و Polling پشتیبان گام بعد در برنامهٔ دمو هستند. [الگوی Loopback](https://www.rfc-editor.org/rfc/rfc8252.html#section-7.3) · [الهام Pairing Code](https://www.rfc-editor.org/rfc/rfc8628.html#section-5)

## اتصال، انقضا و لغو Device Credential

```mermaid
sequenceDiagram
    actor U as عضو مجاز
    participant A as Agent
    participant G as Gateway / Tunnel Adapter
    participant C as Control Plane
    participant P as PostgreSQL
    participant D as Dashboard
    A->>G: Tunnel connect with credential_id + credential_secret
    G->>C: ValidateDeviceCredential
    C->>P: Credential, Node, Tenant and Workspace binding
    alt Credential و Node فعال و در مهلت
        C-->>G: Allow with tenant_id + node_id + workspace_id + expires_at
        G->>C: Tunnel connected
        C->>P: Insert TunnelSession
        C-->>D: Connected via SSE
    else اعتبارنامه یا دستگاه مجاز نیست
        C-->>G: Deny
        G-->>A: Connection denied
    end
    alt لغو دستی
        U->>D: لغو Device Credential
        D->>C: RevokeDeviceCredential
        C->>P: Commit revoked status and scoped Audit Event
        C->>G: Authenticated internal CloseTunnel with tenant_id + tunnel_id
        alt Gateway confirms closure
            G-->>C: Tunnel closed or already closed
            C->>P: Record closed_at and closure reason
        else Gateway unavailable
            C->>P: Keep closure pending
            C->>G: Retry the same CloseTunnel request
        end
    else انقضای 72 ساعت
        Note over G: Stop the matching Tunnel at expires_at
        G->>C: Report closed Tunnel
        C->>P: Record closed_at and closure reason
    end
    C-->>D: Updated Node status via SSE
```

اعتبار Device Credential در دمو از زمان صدور ۷۲ ساعت است. اعتبارسنجی با شناسهٔ Credential، HMAC معتبر، وضعیت Node و Credential و زمان انقضا انجام می‌شود. `workspace_id` از Binding جاری برای محدودهٔ اتصال دمو برمی‌گردد. مجوز درخواست Resource جداگانه طبق `AuthorizeAndResolve` بررسی می‌شود. Gateway زمان انقضا را از Control Plane می‌گیرد و باید قطع Tunnel فعال را اعمال کند. Control Plane لغو را پیش از درخواست قطع ثبت می‌کند. Reconnect با رکورد لغوشده یا منقضی رد می‌شود. آزمون موفق `frp/STCP` باید هر دو رفتار را اثبات کند. [آداپتور Tunnel](technology-stack.md#مسیر-tunnel-و-مسیر-realtime)

### قرارداد داخلی قطع اتصال

`CloseTunnel` فقط از Control Plane احرازشده در شبکهٔ داخلی Coolify در دسترس است. Control Plane درخواست را با `tenant_id` و `tunnel_id` همان نشست می‌فرستد و Gateway تطابق مقصد را کنترل می‌کند. Gateway پس از بسته‌شدن اتصال پاسخ موفق می‌دهد. درخواست تکراری برای همان نشست که قبلاً بسته شده نیز موفق است. فرمان قدیمی به Tunnel جدیدی که همان Node ساخته اعمال نمی‌شود.

در صورت قطع ارتباط با Gateway، Control Plane وضعیت قطع را `Pending` نگه می‌دارد و همان فرمان را با فاصلهٔ افزایشی دوباره می‌فرستد. زمان بسته‌شدن پس از تأیید Gateway ثبت می‌شود. وضعیت Credentialِ لغوشده از زمان Commit معتبر است و Reconnect و درخواست مجوز تازه را همان لحظه رد می‌کند.

## بازیابی همان Node پس از انقضا

```mermaid
sequenceDiagram
    actor U as اپراتور مجاز
    participant D as Dashboard
    participant C as Control Plane
    participant A as Agent
    participant G as Gateway
    participant P as PostgreSQL
    A->>G: Tunnel connect after Credential expiry
    G->>C: ValidateDeviceCredential
    C-->>G: Credential expired
    G-->>A: Connection denied
    U->>D: انتخاب Node ثبت شده
    D->>C: IssueRecoveryToken for node_demo_11
    C->>P: Verify membership and store scoped one-time token HMAC
    C-->>D: Recovery Token for the selected Node
    U->>A: ورود توکن در CLI
    A->>C: RecoverNode with Recovery Token
    C->>P: Atomically consume token and issue fresh Credential for same Node
    P-->>C: Commit and Audit
    C-->>A: same node_id + new credential_id + new credential_secret
```

Recovery Token از عضویت مجاز اپراتور صادر و به همان Node، Tenant و Workspace محدود می‌شود. هنگام مصرف، اختیار بازیابی، وضعیت Node و تخصیص جاری، مهلت و مصرف‌نشدن کنترل می‌شوند. اگر Node غیرفعال است، ابتدا اقدام مجاز اپراتور لازم است. صدور دوباره Resource و Audit قبلی را به همان Node مرتبط نگه می‌دارد. اگر پاسخ Join یا Claim پس از Commit از دست رفت، اپراتور Node ثبت‌شده را در Dashboard پیدا می‌کند و با همین مسیرِ صدور اعتبارنامهٔ تازه آن را بازیابی می‌کند.

## الگوریتم تولید و اعتبارسنجی

- سرور برای Enrollment Token، Claim Proof، Completion Token، Recovery Token و Device Credential هر بار ۳۲ بایت مستقل از CSPRNG می‌گیرد. داده با Base64url بدون padding کد می‌شود و به‌ترتیب پیشوند `enr_`، `claim_`، `cmp_`، `rec_` و `dc_` می‌گیرد. Pairing Code بخش انسانی و هشت نویسهٔ یکنواخت دارد.
- سرور `HMAC-SHA-256(key, purpose + ":" + raw_value)` را ذخیره می‌کند. Purposeها `enroll`، `pair`، `claim`، `complete`، `recover` و `device` هستند. کلید HMAC جدا از دیتابیس نگه‌داری می‌شود. برای رکوردی که با شناسه پیدا شده، HMAC محاسبه‌شده با `hmac.Equal` مقایسه می‌شود.
- مقادیر خام در مرحلهٔ تحویل TLS و در Agentِ دارنده استفاده می‌شوند. رکورد سرور، Audit، URL و Telemetry شامل مقدار خام نیستند. `credential_id` برای یافتن رکورد است و Decision به Secret معتبر و وضعیت رکورد وابسته است.

[Go crypto/rand](https://pkg.go.dev/crypto/rand) · [Go Base64url](https://pkg.go.dev/encoding/base64#RawURLEncoding) · [Go crypto/hmac](https://pkg.go.dev/crypto/hmac)

## Fixtureهای قابل بازتولید

از کلید آزمایشی `matrica-demo-key-do-not-deploy` و Base64url بدون padding استفاده کنید. رکوردها به هیچ محیط واقعی وصل نیستند.

| Purpose | مقدار خام نمونه | HMAC |
| --- | --- | --- |
| `enroll` | `enr_Xpraa0ebwnslSeILRHiArtH42fm_VZRih33xAi9B_Hc` | `dX8Ws-MwOuhRwawZhp5QB0CWdoQGrP93undZuP7lGM0` |
| `pair` | `ECRZ-VFDV` | `9xfK7lXxiR6AUOXxsQseavoBxePhV67Rm4e53qy22Wg` |
| `claim` | `claim_c89OiRWfu3dzITAw42nM8BNiAxdOgzmZY8e4iSR7uv0` | `08IpCejGKuLxzhEwyl2KgJQEBJOS0CueN-TruPSAd-M` |
| `complete` | `cmp_zj2ABx6cCV0sW1YEDLcwx6KmPGb9W364aLzl8rahMTE` | `i77iQHPI5Hcn2LnwRCSDijJZbu33Z-0IQcohF21SuZ8` |
| `recover` | `rec_V1BgDB1dvn8v4-SBpbxNVtFRUsbMxqY7ISRydq-mwc4` | `cgWA7Jg1-BEJ6tkBc8ObX4l9--Nt19mDGCruHSDgS-4` |
| `device` | `dc_ILeXjnPIQVKtDqy4RcOtXC3guWkmKl0cTd-PnkrrWOU` | `dYjetmI95Bs7D7MiT1_6XA54WxG2aFFv2hB_Zx_V7rI` |
| `device` · expired | `dc_lsH7SrqDgRTlI3V-393qU3Og95zHaVFY75IWA6ODtdQ` | `T-hvfiTXNIEkWN82OH9TBx8fl7OI_G8O3K7jXEx8BCw` |
| `device` · recovered | `dc_qu6wELrSscxvRoWpQxm8mcRAMuCFR_w5B8d_I_sUhkw` | `u-O-ygUlbzfqLGsdWGYzOJLfhiIT7QNPLM3OG4Ymy8w` |

### نمونهٔ پاسخ به Agent

```json
{
  "node_id": "node_demo_07",
  "credential_id": "cred_demo_09",
  "credential_secret": "dc_ILeXjnPIQVKtDqy4RcOtXC3guWkmKl0cTd-PnkrrWOU",
  "expires_at": "2026-12-11T10:04:00Z"
}
```

### نمونهٔ رکوردها

نمونه سه حالت مستقل را نشان می‌دهد. `node_demo_07` ثبت و سپس لغو شده، درخواست `enr_demo_42` در جریان تأیید است و `node_demo_11` پس از انقضای Credential بازیابی شده است.

```json
{
  "tenant": { "id": "tenant_demo_01" },
  "workspace": { "id": "ws_demo_01", "tenant_id": "tenant_demo_01" },
  "enrollments": [
    {
      "id": "enr_demo_41",
      "method": "enrollment_token",
      "workspace_id": "ws_demo_01",
      "status": "consumed",
      "expires_at": "2026-12-08T10:15:00Z",
      "consumed_at": "2026-12-08T10:04:00Z",
      "node_id": "node_demo_07",
      "token_hmac": "dX8Ws-MwOuhRwawZhp5QB0CWdoQGrP93undZuP7lGM0"
    },
    {
      "id": "enr_demo_42",
      "method": "platform_approval",
      "workspace_id": "ws_demo_01",
      "status": "approved",
      "approved_by": "usr_demo_17",
      "expires_at": "2026-12-08T10:20:00Z",
      "pairing_code_hmac": "9xfK7lXxiR6AUOXxsQseavoBxePhV67Rm4e53qy22Wg",
      "claim_proof_hmac": "08IpCejGKuLxzhEwyl2KgJQEBJOS0CueN-TruPSAd-M"
    }
  ],
  "completion_token": {
    "enrollment_id": "enr_demo_42",
    "workspace_id": "ws_demo_01",
    "token_hmac": "i77iQHPI5Hcn2LnwRCSDijJZbu33Z-0IQcohF21SuZ8",
    "expires_at": "2026-12-08T10:14:00Z",
    "consumed_at": null
  },
  "nodes": [
    { "id": "node_demo_07", "tenant_id": "tenant_demo_01", "hostname": "qa-api-linux", "os": "linux" },
    { "id": "node_demo_11", "tenant_id": "tenant_demo_01", "hostname": "demo-front", "os": "linux" }
  ],
  "workspace_bindings": [
    { "node_id": "node_demo_07", "workspace_id": "ws_demo_01", "active": true },
    { "node_id": "node_demo_11", "workspace_id": "ws_demo_01", "active": true }
  ],
  "device_credentials": [
    {
      "id": "cred_demo_09",
      "node_id": "node_demo_07",
      "status": "revoked",
      "issued_at": "2026-12-08T10:04:00Z",
      "expires_at": "2026-12-11T10:04:00Z",
      "revoked_at": "2026-12-08T10:11:00Z",
      "secret_hmac": "dYjetmI95Bs7D7MiT1_6XA54WxG2aFFv2hB_Zx_V7rI"
    },
    {
      "id": "cred_demo_22",
      "node_id": "node_demo_11",
      "status": "expired",
      "issued_at": "2026-12-08T10:20:00Z",
      "expires_at": "2026-12-11T10:20:00Z",
      "secret_hmac": "T-hvfiTXNIEkWN82OH9TBx8fl7OI_G8O3K7jXEx8BCw"
    },
    {
      "id": "cred_demo_23",
      "node_id": "node_demo_11",
      "status": "active",
      "issued_at": "2026-12-11T10:30:00Z",
      "expires_at": "2026-12-14T10:30:00Z",
      "secret_hmac": "u-O-ygUlbzfqLGsdWGYzOJLfhiIT7QNPLM3OG4Ymy8w"
    }
  ],
  "recovery_token": {
    "node_id": "node_demo_11",
    "tenant_id": "tenant_demo_01",
    "workspace_id": "ws_demo_01",
    "token_hmac": "cgWA7Jg1-BEJ6tkBc8ObX4l9--Nt19mDGCruHSDgS-4",
    "expires_at": "2026-12-11T10:35:00Z",
    "consumed_at": "2026-12-11T10:30:00Z"
  },
  "tunnel_session": {
    "id": "tun_demo_21",
    "node_id": "node_demo_07",
    "credential_id": "cred_demo_09",
    "status": "closed",
    "closed_at": "2026-12-08T10:11:01Z"
  },
  "audit_event": {
    "type": "device_credential.revoked",
    "actor_id": "usr_demo_17",
    "tenant_id": "tenant_demo_01",
    "workspace_id": "ws_demo_01",
    "node_id": "node_demo_07",
    "credential_id": "cred_demo_09"
  }
}
```
