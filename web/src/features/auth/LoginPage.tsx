import { useState, type FormEvent } from "react";

import { useAuth } from "../../context/AuthContext.tsx";
import { isApiError } from "../../lib/api/index.ts";
import { isCsrfError, isInvalidCredentialsError } from "../../lib/auth/errors.ts";

const MAX_EMAIL_LENGTH = 254;
const MAX_PASSWORD_LENGTH = 128;

export function LoginPage() {
  const { login, authBanner, clearAuthBanner } = useAuth();

  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [errorMessage, setErrorMessage] = useState<string | undefined>(
    undefined,
  );
  const [requestId, setRequestId] = useState<string | undefined>(undefined);

  const handleSubmit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (submitting) {
      return;
    }

    const trimmedEmail = email.trim();
    if (trimmedEmail === "" || trimmedEmail.length > MAX_EMAIL_LENGTH) {
      setErrorMessage("Enter a valid email address.");
      setRequestId(undefined);
      return;
    }
    if (password.length === 0 || password.length > MAX_PASSWORD_LENGTH) {
      setErrorMessage("Enter a valid password.");
      setRequestId(undefined);
      return;
    }

    setSubmitting(true);
    setErrorMessage(undefined);
    setRequestId(undefined);
    clearAuthBanner();

    try {
      await login({ email: trimmedEmail, password });
      setPassword("");
      // Post-login navigation is handled cleanly in one place by PublicOnlyRoute (F16F2-07).
    } catch (error: unknown) {
      // Clear password after failed login (OD-16F2-08).
      setPassword("");

      if (isInvalidCredentialsError(error)) {
        setErrorMessage("Invalid email or password.");
        setRequestId(error.headers.requestId);
      } else if (isApiError(error) && error.status === 429) {
        const delay = error.headers.retryAfterSeconds;
        setErrorMessage(
          delay !== undefined
            ? `Too many sign-in attempts. Try again in ${delay} seconds.`
            : "Too many sign-in attempts. Please wait and try again.",
        );
        setRequestId(error.headers.requestId);
      } else if (isCsrfError(error)) {
        setErrorMessage(
          "Sign-in was rejected by origin verification. Reload the page and try again.",
        );
        setRequestId(error.headers.requestId);
      } else if (isApiError(error)) {
        setErrorMessage(error.detail || "Sign-in failed. Please try again.");
        setRequestId(error.headers.requestId);
      } else {
        setErrorMessage("Sign-in failed. Please try again.");
        setRequestId(undefined);
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <main
      style={{
        fontFamily: "system-ui, sans-serif",
        padding: "2rem",
        maxWidth: "26rem",
        margin: "0 auto",
      }}
    >
      <h1>HookFlow</h1>
      <h2>Sign in</h2>

      {authBanner !== undefined ? (
        <div
          role={authBanner.tone === "warning" ? "alert" : "status"}
          style={{ marginBottom: "1rem", padding: "0.75rem", border: "1px solid #ccc" }}
        >
          <p style={{ margin: 0 }}>{authBanner.message}</p>
        </div>
      ) : null}

      {errorMessage !== undefined ? (
        <div
          role="alert"
          style={{
            marginBottom: "1rem",
            padding: "0.75rem",
            border: "1px solid #c00",
          }}
        >
          <p style={{ margin: 0 }}>{errorMessage}</p>
          {requestId !== undefined ? (
            <p style={{ margin: "0.25rem 0 0", fontSize: "0.85rem" }}>
              Request ID: {requestId}
            </p>
          ) : null}
        </div>
      ) : null}

      <form onSubmit={(e) => void handleSubmit(e)} noValidate>
        <div style={{ marginBottom: "1rem" }}>
          <label htmlFor="login-email" style={{ display: "block" }}>
            Email
          </label>
          <input
            id="login-email"
            name="email"
            type="email"
            autoComplete="username"
            required
            maxLength={MAX_EMAIL_LENGTH}
            value={email}
            disabled={submitting}
            onChange={(e) => setEmail(e.target.value)}
          />
        </div>

        <div style={{ marginBottom: "1rem" }}>
          <label htmlFor="login-password" style={{ display: "block" }}>
            Password
          </label>
          <input
            id="login-password"
            name="password"
            type="password"
            autoComplete="current-password"
            required
            maxLength={MAX_PASSWORD_LENGTH}
            value={password}
            disabled={submitting}
            onChange={(e) => setPassword(e.target.value)}
          />
        </div>

        <button type="submit" disabled={submitting}>
          {submitting ? "Signing in…" : "Sign in"}
        </button>
      </form>
    </main>
  );
}
