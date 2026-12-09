ALTER TABLE oxi_go.operation_events
  DROP CONSTRAINT operation_events_action_check,
  DROP CONSTRAINT operation_events_target_kind_check,
  ADD CONSTRAINT operation_events_action_check CHECK (action IN (
        'upload_committed', 'content_replaced', 'version_restored',
        'moved', 'renamed', 'copied', 'trashed', 'restored', 'purged',
        'drive_created', 'drive_updated', 'drive_deleted', 'group_created', 'group_updated', 'group_deleted',
        'membership_changed', 'quota_changed', 'grant_changed', 'grant_revoked',
        'share_created', 'share_updated', 'share_revoked', 'download_started',
        'account_created', 'account_registered', 'account_active_changed', 'account_role_changed',
        'account_password_reset', 'account_upgraded', 'ownership_transferred', 'registration_changed',
        'mail_eligibility_changed', 'session_revoked', 'job_triggered', 'job_resumed', 'job_paused',
        'job_cancelled', 'banner_created', 'banner_updated', 'banner_deleted', 'theme_selected'
  )),
  ADD CONSTRAINT operation_events_target_kind_check CHECK (target_kind IN
      ('file','folder','archive','drive','group','user','grant','share','setting','session','job_run','banner'));

-- Project committed account transitions into the admin read and export log.
-- Names, passwords, emails and the lifecycle payload never enter this log.
CREATE FUNCTION oxi_go.record_account_operation() RETURNS trigger
LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
  verb text := CASE NEW.action
    WHEN 'account.created' THEN 'account_created'
    WHEN 'account.registered' THEN 'account_registered'
    WHEN 'account.active_changed' THEN 'account_active_changed'
    WHEN 'account.role_changed' THEN 'account_role_changed'
    WHEN 'account.password_reset' THEN 'account_password_reset'
    WHEN 'account.self_upgraded' THEN 'account_upgraded'
    WHEN 'account.ownership_transferred' THEN 'ownership_transferred'
    WHEN 'registration.changed' THEN 'registration_changed'
    WHEN 'account.mail_eligibility' THEN 'mail_eligibility_changed'
    WHEN 'session.revoked' THEN 'session_revoked'
  END;
  kind text := CASE NEW.action
    WHEN 'registration.changed' THEN 'setting'
    WHEN 'session.revoked' THEN 'session'
    ELSE 'user'
  END;
BEGIN
  IF verb IS NOT NULL THEN
    INSERT INTO oxi_go.operation_events(occurred_at,actor_kind,actor_id,action,target_kind,target_id,operation_id,fingerprint)
    VALUES (NEW.occurred_at,'user',coalesce(NEW.actor_id,NEW.target_id),verb,kind,
      coalesce(NEW.target_id,'b5bef89f-74af-41ae-9047-54d6dd762419'),gen_random_uuid(),
      sha256(convert_to(verb || ':' || NEW.id::text,'UTF8')));
  END IF;
  RETURN NEW;
END;
$$;
CREATE TRIGGER account_operations AFTER INSERT ON oxi_go.account_actions
  FOR EACH ROW EXECUTE FUNCTION oxi_go.record_account_operation();
