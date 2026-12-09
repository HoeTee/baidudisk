import { Monitor, LogOut } from 'lucide-react';
import { useEffect, useState } from 'react';
import { Banner } from '@astryxdesign/core/Banner';
import { Button } from '@astryxdesign/core/Button';
import { Card } from '@astryxdesign/core/Card';
import { Heading } from '@astryxdesign/core/Heading';
import { Text } from '@astryxdesign/core/Text';
import { TextInput } from '@astryxdesign/core/TextInput';
import { changePassword, listSessions, revokeSession, updateProfile, type PasswordChange } from '../api/auth';
import { errorMessage } from '../api/client';
import type { SessionSummary } from '../api/types';
import { meEmail, meId, meName } from '../api/types';
import { PageHeader } from '../components/PageHeader';
import { LANGUAGES, setLocale, useLocale, useT } from '../i18n';
import { isEmail } from '../lib/forms';
import { formatDateTime } from '../lib/ui';
import { reloadMe, useSession } from '../state/session';
import './pages.css';

/** `/profile` — identity, language, password rotation and live sessions. */
export function ProfilePage() {
  const t = useT();
  const locale = useLocale();
  const session = useSession();
  const me = session.me;
  const userId = me ? meId(me) : '';

  const [displayName, setDisplayName] = useState('');
  const [email, setEmail] = useState('');
  const [profileError, setProfileError] = useState<string | null>(null);
  const [profileNotice, setProfileNotice] = useState<string | null>(null);
  const [profileBusy, setProfileBusy] = useState(false);

  const [current, setCurrent] = useState('');
  const [next, setNext] = useState('');
  const [confirm, setConfirm] = useState('');
  const [pwError, setPwError] = useState<string | null>(null);
  const [pwNotice, setPwNotice] = useState<string | null>(null);
  const [pwBusy, setPwBusy] = useState(false);

  const [sessions, setSessions] = useState<SessionSummary[]>([]);
  const [sessionsError, setSessionsError] = useState<string | null>(null);
  const [revokeBusy, setRevokeBusy] = useState<string | null>(null);

  useEffect(() => {
    if (!me) return;
    setDisplayName(meName(me));
    setEmail(meEmail(me));
  }, [me]);

  const loadSessions = async () => {
    try {
      const { data } = await listSessions({ limit: 50 });
      setSessions(data.sessions);
      setSessionsError(null);
    } catch (error_) {
      setSessionsError(errorMessage(error_));
    }
  };

  useEffect(() => {
    void loadSessions();
  }, [userId]);

  const saveProfile = async () => {
    if (!isEmail(email)) {
      setProfileError(t('profile.emailRequired'));
      return;
    }
    setProfileBusy(true);
    setProfileError(null);
    try {
      await updateProfile({ username: displayName.trim() || undefined });
      const updated = await reloadMe();
      if (updated) {
        setDisplayName(meName(updated));
        setEmail(meEmail(updated));
      }
      setProfileNotice(t('profile.saved'));
    } catch (error_) {
      setProfileError(errorMessage(error_));
    } finally {
      setProfileBusy(false);
    }
  };

  const minPassword = session.config?.auth.min_password_length ?? 8;
  const submitPassword = async () => {
    if (next.length < minPassword) {
      setPwError(t('login.passwordTooShort', { min: minPassword }));
      return;
    }
    if (next !== confirm) {
      setPwError(t('login.passwordMismatch'));
      return;
    }
    setPwBusy(true);
    setPwError(null);
    try {
      const input: PasswordChange = { current_password: current, new_password: next };
      await changePassword(input);
      setCurrent('');
      setNext('');
      setConfirm('');
      setPwNotice(t('profile.passwordChanged'));
    } catch (error_) {
      setPwError(errorMessage(error_));
    } finally {
      setPwBusy(false);
    }
  };

  const revoke = async (id: string) => {
    setRevokeBusy(id);
    try {
      await revokeSession(id);
      await loadSessions();
    } catch (error_) {
      setSessionsError(errorMessage(error_));
    } finally {
      setRevokeBusy(null);
    }
  };

  return (
    <div className="page">
      <PageHeader title={t('nav.profile')} description={t('profile.hint')} />
      <div className="page__body profile">
        <div className="profile__grid">
          <Card variant="default" padding={4} className="profile__card" data-testid="profile-identity-card">
            <Heading level={3} className="profile__title">
              {t('profile.identity')}
            </Heading>
            {profileNotice ? <Banner status="success" title={profileNotice} isDismissable onDismiss={() => setProfileNotice(null)} /> : null}
            {profileError ? <Banner status="error" title={profileError} isDismissable onDismiss={() => setProfileError(null)} /> : null}
            <TextInput label={t('profile.displayName')} value={displayName} onChange={setDisplayName} placeholder={t('profile.displayNamePlaceholder')} data-testid="profile-display-name" />
            <TextInput label={t('login.email')} type="email" value={email} onChange={setEmail} isReadOnly isDisabled description={t('profile.emailReadOnly')} data-testid="profile-email" />
            <div className="profile__field">
              <span className="profile__label">{t('nav.language')}</span>
              <div className="profile__langs" role="radiogroup" aria-label={t('nav.language')}>
                {LANGUAGES.map((language) => (
                  <button
                    key={language.code}
                    type="button"
                    role="radio"
                    aria-checked={locale === language.code}
                    className={`profile__lang pressable${locale === language.code ? ' profile__lang--active' : ''}`}
                    onClick={() => setLocale(language.code)}
                    data-testid={`profile-lang-${language.code}`}
                  >
                    {language.name}
                  </button>
                ))}
              </div>
            </div>
            <Button type="button" variant="primary" label={t('common.save')} isLoading={profileBusy} onClick={() => void saveProfile()} data-testid="profile-save-btn" />
          </Card>

          <Card variant="default" padding={4} className="profile__card" data-testid="profile-password-card">
            <Heading level={3} className="profile__title">
              {t('profile.password')}
            </Heading>
            {pwNotice ? <Banner status="success" title={pwNotice} isDismissable onDismiss={() => setPwNotice(null)} /> : null}
            {pwError ? <Banner status="error" title={pwError} isDismissable onDismiss={() => setPwError(null)} /> : null}
            <form
              onSubmit={(event) => {
                event.preventDefault();
                void submitPassword();
              }}
            >
              <TextInput label={t('profile.currentPassword')} type="password" value={current} onChange={setCurrent} autoComplete="current-password" isRequired data-testid="profile-current-password" />
              <TextInput
                label={t('profile.newPassword')}
                type="password"
                value={next}
                onChange={setNext}
                autoComplete="new-password"
                isRequired
                description={t('login.passwordTooShort', { min: minPassword })}
                data-testid="profile-new-password"
              />
              <TextInput label={t('login.confirmPassword')} type="password" value={confirm} onChange={setConfirm} autoComplete="new-password" isRequired data-testid="profile-confirm-password" />
              <Button type="submit" variant="primary" label={t('profile.changePassword')} isLoading={pwBusy} isDisabled={!current || !next || !confirm} data-testid="profile-password-submit" />
            </form>
          </Card>
        </div>

        <Card variant="default" padding={4} className="profile__card profile__card--wide" data-testid="profile-sessions-card">
          <div className="profile__sessions-head">
            <Heading level={3} className="profile__title">
              {t('profile.sessions')}
            </Heading>
            <Text size="sm" color="secondary">
              {t('profile.sessionsHint', { count: sessions.length })}
            </Text>
          </div>
          {sessionsError ? <Banner status="error" title={sessionsError} isDismissable onDismiss={() => setSessionsError(null)} /> : null}
          <ul className="sessions">
            {sessions.map((item) => (
              <li key={item.id} className={`sessions__row${item.is_current ? ' sessions__row--current' : ''}`} data-testid="session-row">
                <span className="sessions__icon">
                  <Monitor size={16} />
                </span>
                <span className="sessions__body">
                  <span className="sessions__title">
                    {item.user_agent?.split(' ')[0] || t('profile.unknownDevice')}
                    {item.is_current ? <span className="sessions__badge">{t('profile.currentSession')}</span> : null}
                  </span>
                  <span className="sessions__meta">
                    {item.last_seen_ip || item.created_ip || '—'} · {formatDateTime(item.last_seen_at, locale)}
                    {item.is_revoked ? ` · ${t('profile.revoked')}` : item.is_online ? ` · ${t('profile.online')}` : ''}
                  </span>
                </span>
                <Button
                  type="button"
                  variant="secondary"
                  size="sm"
                  label={t('profile.revoke')}
                  icon={<LogOut size={14} />}
                  isLoading={revokeBusy === item.id}
                  isDisabled={item.is_revoked || revokeBusy !== null}
                  onClick={() => void revoke(item.id)}
                  data-testid="session-revoke-btn"
                />
              </li>
            ))}
          </ul>
        </Card>
      </div>
    </div>
  );
}
