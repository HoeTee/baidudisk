//! Member permission, quota floor, and group-folder cap for baidudisk.
//!
//! 1G is 1 GiB: 1024³ = 1_073_741_824 bytes, the same unit OxiCloud stores in
//! `storage_quota_bytes`.

/// SPEC 可管理, 可分享下载, 仅查看, 仅上传, 编辑.
/// These are not OxiCloud's Viewer, Contributor, Editor, Commenter, or Owner.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum MemberLevel {
    Manage,
    ShareDownload,
    ViewOnly,
    UploadOnly,
    Edit,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum MemberOp {
    List,
    ViewMetadata,
    Download,
    Upload,
    Update,
    Delete,
    ShareLink,
    ChangeGrants,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Atom {
    Read,
    Create,
    Update,
    Delete,
    Share,
    Manage,
}

pub const GIBIBYTE: i64 = 1_073_741_824;
pub const MAX_GROUP_FOLDERS: i64 = 200;

impl MemberLevel {
    pub const ALL: [MemberLevel; 5] = [
        MemberLevel::Manage,
        MemberLevel::ShareDownload,
        MemberLevel::ViewOnly,
        MemberLevel::UploadOnly,
        MemberLevel::Edit,
    ];

    pub fn wire(self) -> &'static str {
        match self {
            MemberLevel::Manage => "bd_manage",
            MemberLevel::ShareDownload => "bd_share_download",
            MemberLevel::ViewOnly => "bd_view_only",
            MemberLevel::UploadOnly => "bd_upload_only",
            MemberLevel::Edit => "bd_edit",
        }
    }

    pub fn parse(value: &str) -> Option<Self> {
        Self::ALL.into_iter().find(|level| level.wire() == value)
    }

    pub fn label_zh(self) -> &'static str {
        match self {
            MemberLevel::Manage => "可管理",
            MemberLevel::ShareDownload => "可分享下载",
            MemberLevel::ViewOnly => "仅查看",
            MemberLevel::UploadOnly => "仅上传",
            MemberLevel::Edit => "编辑",
        }
    }

    pub fn atoms(self) -> &'static [Atom] {
        match self {
            MemberLevel::Manage => &[
                Atom::Read,
                Atom::Create,
                Atom::Update,
                Atom::Delete,
                Atom::Share,
                Atom::Manage,
            ],
            MemberLevel::ShareDownload => &[Atom::Read, Atom::Share],
            MemberLevel::ViewOnly => &[Atom::Read],
            MemberLevel::UploadOnly => &[Atom::Create],
            MemberLevel::Edit => &[
                Atom::Read,
                Atom::Create,
                Atom::Update,
                Atom::Delete,
                Atom::Share,
            ],
        }
    }

    pub fn allows(self, op: MemberOp) -> bool {
        match self {
            MemberLevel::Manage => true,
            MemberLevel::ShareDownload => matches!(
                op,
                MemberOp::List | MemberOp::ViewMetadata | MemberOp::Download | MemberOp::ShareLink
            ),
            MemberLevel::ViewOnly => matches!(op, MemberOp::List | MemberOp::ViewMetadata),
            MemberLevel::UploadOnly => matches!(op, MemberOp::Upload),
            MemberLevel::Edit => !matches!(op, MemberOp::ChangeGrants),
        }
    }
}

pub fn quota_assignment_allowed(bytes: i64) -> bool {
    bytes >= GIBIBYTE
}

/// `used + additional == quota` is allowed. A larger sum is not.
/// A non-positive quota is not a member assignment; callers reject it first.
pub fn upload_fits(used: i64, additional: u64, quota: i64) -> bool {
    if quota <= 0 {
        return false;
    }
    let additional = i64::try_from(additional).unwrap_or(i64::MAX);
    additional <= quota && used.saturating_add(additional) <= quota
}

pub fn group_folder_create_allowed(existing_shared_drives: i64) -> bool {
    existing_shared_drives < MAX_GROUP_FOLDERS
}

#[cfg(test)]
mod tests {
    use super::*;

    const OPS: [MemberOp; 8] = [
        MemberOp::List,
        MemberOp::ViewMetadata,
        MemberOp::Download,
        MemberOp::Upload,
        MemberOp::Update,
        MemberOp::Delete,
        MemberOp::ShareLink,
        MemberOp::ChangeGrants,
    ];

    fn expect(level: MemberLevel) -> [bool; 8] {
        match level {
            MemberLevel::Manage => [true; 8],
            MemberLevel::ShareDownload => [true, true, true, false, false, false, true, false],
            MemberLevel::ViewOnly => [true, true, false, false, false, false, false, false],
            MemberLevel::UploadOnly => [false, false, false, true, false, false, false, false],
            MemberLevel::Edit => [true, true, true, true, true, true, true, false],
        }
    }

    #[test]
    fn each_level_matches_the_allow_deny_matrix() {
        for level in MemberLevel::ALL {
            let got: Vec<bool> = OPS.iter().copied().map(|op| level.allows(op)).collect();
            assert_eq!(got, expect(level), "{}", level.label_zh());
        }
    }

    #[test]
    fn view_only_can_read_and_cannot_download() {
        assert!(MemberLevel::ViewOnly.atoms().contains(&Atom::Read));
        assert!(!MemberLevel::ViewOnly.allows(MemberOp::Download));
        assert!(MemberLevel::ShareDownload.allows(MemberOp::Download));
        assert!(!MemberLevel::ShareDownload.atoms().contains(&Atom::Create));
        assert!(MemberLevel::Edit.atoms().contains(&Atom::Delete));
        assert!(!MemberLevel::Edit.atoms().contains(&Atom::Manage));
        assert!(MemberLevel::UploadOnly.atoms() == [Atom::Create]);
    }

    #[test]
    fn wire_names_round_trip_and_are_not_oxicloud_roles() {
        for level in MemberLevel::ALL {
            assert_eq!(MemberLevel::parse(level.wire()), Some(level));
            assert!(level.wire().starts_with("bd_"));
        }
        assert!(MemberLevel::parse("viewer").is_none());
        assert!(MemberLevel::parse("editor").is_none());
        assert!(MemberLevel::parse("owner").is_none());
    }

    #[test]
    fn quota_floor_is_one_gibibyte() {
        assert_eq!(GIBIBYTE, 1024 * 1024 * 1024);
        assert!(!quota_assignment_allowed(0));
        assert!(!quota_assignment_allowed(GIBIBYTE - 1));
        assert!(quota_assignment_allowed(GIBIBYTE));
        assert!(quota_assignment_allowed(GIBIBYTE + 1));
    }

    #[test]
    fn upload_allows_exact_remaining_and_rejects_one_more_byte() {
        assert!(upload_fits(0, GIBIBYTE as u64, GIBIBYTE));
        assert!(!upload_fits(0, (GIBIBYTE as u64) + 1, GIBIBYTE));
        assert!(upload_fits(GIBIBYTE - 1, 1, GIBIBYTE));
        assert!(!upload_fits(GIBIBYTE, 1, GIBIBYTE));
        assert!(!upload_fits(0, 1, 0));
    }

    #[test]
    fn group_folder_cap_rejects_the_201st() {
        assert!(group_folder_create_allowed(0));
        assert!(group_folder_create_allowed(199));
        assert!(!group_folder_create_allowed(200));
        assert!(!group_folder_create_allowed(201));
        assert_eq!(MAX_GROUP_FOLDERS, 200);
    }
}
