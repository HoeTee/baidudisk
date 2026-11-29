use chrono::{DateTime, Utc};
use uuid::Uuid;

/// Account id taken from OxiCloud. Distinct from a share id or a file id.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct UserId(Uuid);

impl UserId {
    pub fn new(id: Uuid) -> Self {
        Self(id)
    }

    pub fn from_u128(value: u128) -> Self {
        Self(Uuid::from_u128(value))
    }

    pub fn as_uuid(&self) -> Uuid {
        self.0
    }
}

/// The kind of OxiCloud item a share points at.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ShareItem {
    File,
    Folder,
}

/// One share is either open or revoked. Expiry lives only on an open share.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ShareLife {
    Open { expires_at: Option<DateTime<Utc>> },
    Revoked { at: DateTime<Utc> },
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Deny {
    Unauthenticated,
    Revoked,
    Expired,
    Forbidden,
    BadCode,
}

/// `is_recipient` is true for the owner or a listed recipient.
/// `code_ok` is true when the share stores no code, or the supplied code matches.
pub fn admit(
    user: Option<UserId>,
    life: &ShareLife,
    is_recipient: bool,
    code_ok: bool,
    now: DateTime<Utc>,
) -> Result<(), Deny> {
    if user.is_none() {
        return Err(Deny::Unauthenticated);
    }
    match life {
        ShareLife::Revoked { .. } => return Err(Deny::Revoked),
        ShareLife::Open {
            expires_at: Some(expires_at),
        } if *expires_at <= now => return Err(Deny::Expired),
        ShareLife::Open { .. } => {}
    }
    if !is_recipient {
        return Err(Deny::Forbidden);
    }
    if !code_ok {
        return Err(Deny::BadCode);
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::Duration;

    fn user() -> UserId {
        UserId::from_u128(1)
    }

    fn open_forever() -> ShareLife {
        ShareLife::Open { expires_at: None }
    }

    #[test]
    fn correct_code_with_no_user_is_unauthenticated() {
        let now = Utc::now();
        let err = admit(None, &open_forever(), true, true, now).unwrap_err();
        assert_eq!(err, Deny::Unauthenticated);
    }

    #[test]
    fn no_user_wins_over_revoked_expired_forbidden_and_bad_code() {
        let now = Utc::now();
        let life = ShareLife::Revoked { at: now };
        let err = admit(None, &life, false, false, now).unwrap_err();
        assert_eq!(err, Deny::Unauthenticated);
    }

    #[test]
    fn revoked_wins_over_expiry_membership_and_code() {
        let now = Utc::now();
        let life = ShareLife::Revoked { at: now };
        let err = admit(Some(user()), &life, false, false, now).unwrap_err();
        assert_eq!(err, Deny::Revoked);
    }

    #[test]
    fn expiry_equal_to_now_wins_over_membership_and_code() {
        let now = Utc::now();
        let life = ShareLife::Open {
            expires_at: Some(now),
        };
        let err = admit(Some(user()), &life, false, false, now).unwrap_err();
        assert_eq!(err, Deny::Expired);
    }

    #[test]
    fn future_expiry_is_not_expired() {
        let now = Utc::now();
        let life = ShareLife::Open {
            expires_at: Some(now + Duration::seconds(1)),
        };
        assert_eq!(admit(Some(user()), &life, true, true, now), Ok(()));
    }

    #[test]
    fn neither_recipient_nor_owner_is_forbidden_before_bad_code() {
        let now = Utc::now();
        let err = admit(Some(user()), &open_forever(), false, false, now).unwrap_err();
        assert_eq!(err, Deny::Forbidden);
    }

    #[test]
    fn wrong_code_is_bad_code_for_a_recipient() {
        let now = Utc::now();
        let err = admit(Some(user()), &open_forever(), true, false, now).unwrap_err();
        assert_eq!(err, Deny::BadCode);
    }

    #[test]
    fn owner_still_needs_a_correct_code_and_an_open_unexpired_share() {
        let now = Utc::now();
        let err = admit(Some(user()), &open_forever(), true, false, now).unwrap_err();
        assert_eq!(err, Deny::BadCode);
        let expired = ShareLife::Open {
            expires_at: Some(now - Duration::seconds(1)),
        };
        let err = admit(Some(user()), &expired, true, true, now).unwrap_err();
        assert_eq!(err, Deny::Expired);
        let revoked = ShareLife::Revoked { at: now };
        let err = admit(Some(user()), &revoked, true, true, now).unwrap_err();
        assert_eq!(err, Deny::Revoked);
    }

    #[test]
    fn allow_when_logged_in_recipient_code_ok_and_not_expired() {
        let now = Utc::now();
        let life = ShareLife::Open {
            expires_at: Some(now + Duration::hours(1)),
        };
        assert_eq!(admit(Some(user()), &life, true, true, now), Ok(()));
        assert_eq!(
            admit(Some(user()), &open_forever(), true, true, now),
            Ok(())
        );
    }
}
