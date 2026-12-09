import { Cloud } from 'lucide-react';
import { motion } from 'motion/react';
import { useState } from 'react';
import type { FormEvent } from 'react';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Heading } from '@astryxdesign/core/Heading';
import { Text } from '@astryxdesign/core/Text';
import { TextInput } from '@astryxdesign/core/TextInput';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { ApiError } from '../api/client';
import { isExternal } from '../api/types';
import { setup, type LoginInput } from '../api/auth';
import { useT } from '../i18n';
import { isEmail, useForm } from '../lib/forms';
import { safeNextPath } from '../lib/redirect';
import { spring } from '../lib/ui';
import { LanguageSwitcher } from '../components/LanguageSwitcher';
import { login, reloadConfig, useSession } from '../state/session';
import './login.css';

type FormMode = 'login' | 'setup';

type FieldErrors = Partial<Record<'username' | 'email' | 'password' | 'confirm', string>>;

export function LoginPage() {
  const t = useT();
  const navigate = useNavigate();
  const [params] = useSearchParams();
  // Only a site-relative path is honoured, so a crafted `next` cannot send a
  // fresh session off-site.
  const nextPath = safeNextPath(params.get('next'));
  const session = useSession();
  const initialized = session.config?.initialized !== false;
  const [setupDone, setSetupDone] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [errors, setErrors] = useState<FieldErrors>({});
  const form = useForm({ username: '', email: '', password: '', confirm: '' });
  const minPassword = session.config?.auth.min_password_length ?? 8;

  const activeMode: FormMode = !initialized && !setupDone ? 'setup' : 'login';
  const submitLabel = busy
    ? activeMode === 'setup'
      ? t('login.setupSubmitting')
      : t('login.submitting')
    : activeMode === 'setup'
      ? t('login.setupSubmit')
      : t('login.submit');

  const validate = (): FieldErrors => {
    const next: FieldErrors = {};
    if (!form.values.username.trim()) next.username = t('login.usernameRequired');
    if (activeMode === 'setup') {
      if (!isEmail(form.values.email)) next.email = t('login.emailRequired');
      if (form.values.password.length < minPassword) next.password = t('login.passwordTooShort', { min: minPassword });
      else if (form.values.password !== form.values.confirm) next.confirm = t('login.passwordMismatch');
    } else if (!form.values.password) {
      next.password = t('login.passwordRequired');
    }
    return next;
  };

  const describe = (error: unknown): string => {
    if (error instanceof ApiError) {
      switch (error.errorType) {
        case 'invalid_credentials':
          return t('login.invalidCredentials');
        case 'already_initialized':
          return t('login.alreadyInitialized');
        case 'busy':
          return t('login.busy');
        case 'PasswordChangeRequired':
          return t('login.passwordTooShort', { min: minPassword });
        default:
          if (error.status === 429) return t('login.busy');
          return error.message || t('login.requestFailed');
      }
    }
    return t('common.networkError');
  };

  const onSubmit = async (event: FormEvent) => {
    event.preventDefault();
    const next = validate();
    setErrors(next);
    if (Object.keys(next).length) return;
    setError(null);
    setNotice(null);
    setBusy(true);
    try {
      if (activeMode === 'setup') {
        await setup({
          username: form.values.username.trim(),
          email: form.values.email.trim(),
          password: form.values.password
        });
        await reloadConfig();
        form.reset();
        setSetupDone(true);
        setNotice(t('login.setupDone'));
      } else {
        const input: LoginInput = { username: form.values.username.trim(), password: form.values.password };
        const me = await login(input);
        if (isExternal(me)) {
          navigate('/shared-with-me', { replace: true });
        } else {
          navigate(nextPath ?? '/files', { replace: true });
        }
      }
    } catch (error_) {
      setError(describe(error_));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="login">
      <div className="login__ambient" aria-hidden="true">
        <span className="login__blob login__blob--one" />
        <span className="login__blob login__blob--two" />
        <span className="login__blob login__blob--three" />
      </div>
      <LanguageSwitcher className="login__lang" />

      <motion.div
        className="login__card glass glass--strong"
        initial={{ opacity: 0, y: 14, scale: 0.985 }}
        animate={{ opacity: 1, y: 0, scale: 1 }}
        transition={spring}
      >
        <Card variant="transparent" padding={0} className="login__inner" data-testid="login-card">
          <div className="login__brand">
            <span className="login__glyph">
              <Cloud size={28} strokeWidth={2.4} />
            </span>
          </div>
          <Heading level={1} className="login__title">
            {activeMode === 'setup' ? t('login.setupTitle') : t('login.welcome')}
          </Heading>
          <Text className="login__subtitle" size="base">
            {activeMode === 'setup' ? t('login.setupSubtitle') : t('login.subtitle')}
          </Text>

          {notice ? (
            <Banner status="success" title={notice} isDismissable onDismiss={() => setNotice(null)} className="login__banner" />
          ) : null}
          {error ? (
            <Banner status="error" title={error} isDismissable onDismiss={() => setError(null)} className="login__banner" />
          ) : null}

          <form className="login__form" onSubmit={onSubmit} noValidate>
            <div className="login__field">
              <TextInput
                label={t('login.username')}
                placeholder={t('login.usernamePlaceholder')}
                value={form.values.username}
                onChange={(value) => form.set('username', value)}
                autoComplete="username"
                isRequired
                status={errors.username ? { type: 'error', message: errors.username } : undefined}
                data-testid="login-username-input"
              />
            </div>
            {activeMode === 'setup' ? (
              <div className="login__field">
                <TextInput
                  label={t('login.email')}
                  type="email"
                  placeholder={t('login.emailPlaceholder')}
                  value={form.values.email}
                  onChange={(value) => form.set('email', value)}
                  autoComplete="email"
                  isRequired
                  status={errors.email ? { type: 'error', message: errors.email } : undefined}
                  data-testid="login-email-input"
                />
              </div>
            ) : null}
            <div className="login__field">
              <TextInput
                label={t('login.password')}
                type="password"
                placeholder={t('login.passwordPlaceholder')}
                value={form.values.password}
                onChange={(value) => form.set('password', value)}
                autoComplete={activeMode === 'setup' ? 'new-password' : 'current-password'}
                isRequired
                status={errors.password ? { type: 'error', message: errors.password } : undefined}
                data-testid="login-password-input"
              />
            </div>
            {activeMode === 'setup' ? (
              <div className="login__field">
                <TextInput
                  label={t('login.confirmPassword')}
                  type="password"
                  placeholder={t('login.confirmPasswordPlaceholder')}
                  value={form.values.confirm}
                  onChange={(value) => form.set('confirm', value)}
                  autoComplete="new-password"
                  isRequired
                  status={errors.confirm ? { type: 'error', message: errors.confirm } : undefined}
                  data-testid="login-confirm-input"
                />
              </div>
            ) : null}

            <Button
              type="submit"
              variant="primary"
              size="lg"
              width="100%"
              label={submitLabel}
              isLoading={busy}
              className="login__submit pressable"
              data-testid="login-submit-btn"
            />
          </form>
        </Card>
      </motion.div>
      <p className="login__footer">{t('app.tagline')} · OxiCloud</p>
    </div>
  );
}
