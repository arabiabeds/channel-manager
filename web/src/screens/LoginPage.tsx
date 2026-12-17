import { useState, type FormEvent } from "react";
import { ApiError } from "../api/client";
import { useAuth } from "../auth/AuthContext";
import { LangToggle } from "../components/LangToggle";
import { Mark } from "../components/Mark";
import { ModeToggle } from "../components/ModeToggle";
import { msg, useT, type Msg } from "../lib/i18n";
import { Button, TextField } from "../components/ui";
import { useDocumentTitle } from "../lib/title";

export function LoginPage({ expired }: { expired?: boolean }) {
  const { login } = useAuth();
  const t = useT();
  const [password, setPassword] = useState("");
  const [error, setError] = useState<string | Msg | null>(null);
  const [busy, setBusy] = useState(false);
  useDocumentTitle([t("login.title")]);

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (!password) {
      setError(msg("login.required"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await login(password);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) setError(msg("login.wrong"));
      else if (err instanceof ApiError && err.status === 429) setError(msg("login.rateLimited"));
      else setError(err instanceof Error ? err.message : msg("login.failed"));
      setPassword("");
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="login">
      <div className="login__card">
        <section className="login__brand" aria-labelledby="login-name">
          <Mark size={56} className="login__mark" />
          <h1 id="login-name" className="login__name">Channel Manager</h1>
          <p className="login__intro">{t("login.intro")}</p>
        </section>
        <div className="login__side">
          {expired && !error && <p className="note mb-4" role="status">{t("login.expired")}</p>}
          <form onSubmit={submit} className="login__form" noValidate>
            {/* A hidden user name lets a password manager file the entry. */}
            <input type="text" name="username" autoComplete="username" value="channel-manager" readOnly hidden />
            <TextField label={t("login.password")} type="password" name="password" autoComplete="current-password" required
              value={password} onChange={(e) => setPassword(e.target.value)} autoFocus />
            {error && <p role="alert" className="mb-2 text-error">{t.m(error)}</p>}
            <Button type="submit" variant="primary" loading={busy}>{t("login.submit")}</Button>
          </form>
          <div className="login__foot">
            <ModeToggle />
            <LangToggle />
          </div>
        </div>
      </div>
    </main>
  );
}
