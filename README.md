# instagram-app-login

Logs in to Instagram the way its Android app does, and asks one question at a time: the password, how to confirm that
it's you, the code. It is a small program around the app login of [mautrix-meta](https://github.com/mautrix/meta), which
does the real work, for apps that aren't written in Go.

It isn't made or approved by Instagram. Unofficial logins are against Instagram's terms and can get an account restricted.
It doesn't solve or skip any check: what Instagram asks for goes to the person who logs in.

## Build

    go build -tags goolm

## Use

One process is one login. It reads and writes lines of JSON. The first line starts it:

    {"username": "ana", "password": "…", "proxy": "http://user:password@host:port", "phone": {…}}

`proxy` and `phone` are optional. Set `TZ` to the user's time zone. Without a password it only opens the login and ends,
which shows whether Instagram can be reached.

It then writes these, one per line:

| Line | Meaning |
| --- | --- |
| `{"phone": {…}}` | What Instagram recognises this phone by. Keep it, encrypted, and give it to the next login of the same person. |
| `{"step": {"kind": …}}` | A question. See below. |
| `{"log": "…"}` | For your log. Never what was typed, and no addresses, codes or keys. |
| `{"session": {…}, "app": {…}}` | Done. `app` says how later requests must describe themselves. |
| `{"error": {"code": …, "text": …, "detail": …}}` | It ended. `text` is Instagram's, and `detail` is safe to log. |

| `kind` | Answer with |
| --- | --- |
| `credentials` | `{"username": "…", "password": "…"}` |
| `choose` | `{"choice": "one of the options"}` |
| `code` | `{"code": "…"}` |
| `puzzle` | `{"code": "the characters in the image"}` |
| `approve` | Nothing. It continues once the user has approved the login in their Instagram app. |

If Instagram opens with an approval, it stays there and keeps asking whether it was approved, also while the user looks at the other
ways. Its answers are logged by the names of what they run, without values.

If a step has `"another": true` or `"resend": true`, `{"action": "another"}` or `{"action": "resend"}` works too.
Closing the input ends the program.

## Licence

AGPL-3.0-or-later, like mautrix-meta. See [LICENSE](LICENSE).
