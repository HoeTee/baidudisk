#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum DenialReason {
    OrgDownloadsDisabled,
    UserDownloadsDisabled,
    FileDownloadsDisabled,
    DownloadLimitReached,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ControlsSnapshot {
    pub watermark_enabled: bool,
    pub downloads_enabled: bool,
    pub user_download_allowed: bool,
    pub file_download_allowed: bool,
    pub max_downloads_per_user: Option<u32>,
    pub downloads_used: u32,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct TransferDecision {
    pub denial: Option<DenialReason>,
    pub watermark: bool,
    pub counts: bool,
}

pub fn decide(snapshot: &ControlsSnapshot) -> TransferDecision {
    let denial = if !snapshot.downloads_enabled {
        Some(DenialReason::OrgDownloadsDisabled)
    } else if !snapshot.user_download_allowed {
        Some(DenialReason::UserDownloadsDisabled)
    } else if !snapshot.file_download_allowed {
        Some(DenialReason::FileDownloadsDisabled)
    } else if snapshot
        .max_downloads_per_user
        .is_some_and(|max| snapshot.downloads_used >= max)
    {
        Some(DenialReason::DownloadLimitReached)
    } else {
        None
    };
    let allowed = denial.is_none();
    TransferDecision {
        denial,
        watermark: allowed && snapshot.watermark_enabled,
        counts: allowed && snapshot.max_downloads_per_user.is_some(),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn base() -> ControlsSnapshot {
        ControlsSnapshot {
            watermark_enabled: false,
            downloads_enabled: true,
            user_download_allowed: true,
            file_download_allowed: true,
            max_downloads_per_user: None,
            downloads_used: 0,
        }
    }

    #[test]
    fn org_disabled_denies_before_user_file_and_limit() {
        let mut snapshot = base();
        snapshot.downloads_enabled = false;
        snapshot.user_download_allowed = false;
        snapshot.file_download_allowed = false;
        snapshot.max_downloads_per_user = Some(0);
        snapshot.downloads_used = 9;
        snapshot.watermark_enabled = true;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, Some(DenialReason::OrgDownloadsDisabled));
        assert!(!decision.watermark);
        assert!(!decision.counts);
    }

    #[test]
    fn user_disabled_denies_before_file_and_limit() {
        let mut snapshot = base();
        snapshot.user_download_allowed = false;
        snapshot.file_download_allowed = false;
        snapshot.max_downloads_per_user = Some(1);
        snapshot.downloads_used = 1;
        snapshot.watermark_enabled = true;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, Some(DenialReason::UserDownloadsDisabled));
        assert!(!decision.watermark);
        assert!(!decision.counts);
    }

    #[test]
    fn file_disabled_denies_before_limit() {
        let mut snapshot = base();
        snapshot.file_download_allowed = false;
        snapshot.max_downloads_per_user = Some(1);
        snapshot.downloads_used = 4;
        snapshot.watermark_enabled = true;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, Some(DenialReason::FileDownloadsDisabled));
        assert!(!decision.watermark);
        assert!(!decision.counts);
    }

    #[test]
    fn limit_reached_when_used_equals_max() {
        let mut snapshot = base();
        snapshot.max_downloads_per_user = Some(3);
        snapshot.downloads_used = 3;
        snapshot.watermark_enabled = true;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, Some(DenialReason::DownloadLimitReached));
        assert!(!decision.watermark);
        assert!(!decision.counts);
    }

    #[test]
    fn max_zero_denies_before_any_use() {
        let mut snapshot = base();
        snapshot.max_downloads_per_user = Some(0);
        snapshot.downloads_used = 0;
        snapshot.watermark_enabled = true;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, Some(DenialReason::DownloadLimitReached));
        assert!(!decision.counts);
    }

    #[test]
    fn one_below_max_is_allowed_and_counts() {
        let mut snapshot = base();
        snapshot.max_downloads_per_user = Some(3);
        snapshot.downloads_used = 2;
        snapshot.watermark_enabled = true;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, None);
        assert!(decision.watermark);
        assert!(decision.counts);
    }

    #[test]
    fn missing_max_is_unlimited_and_does_not_count() {
        let mut snapshot = base();
        snapshot.max_downloads_per_user = None;
        snapshot.downloads_used = 10_000;
        snapshot.watermark_enabled = false;
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, None);
        assert!(!decision.watermark);
        assert!(!decision.counts);
    }

    #[test]
    fn watermark_stays_off_when_the_flag_is_off() {
        let snapshot = base();
        let decision = decide(&snapshot);
        assert_eq!(decision.denial, None);
        assert!(!decision.watermark);
        assert!(!decision.counts);
    }

    #[test]
    fn watermark_turns_on_only_when_the_transfer_is_allowed() {
        let mut allowed = base();
        allowed.watermark_enabled = true;
        assert!(decide(&allowed).watermark);

        let mut denied = allowed.clone();
        denied.downloads_enabled = false;
        assert!(!decide(&denied).watermark);
    }
}
