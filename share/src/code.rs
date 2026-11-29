use argon2::{
    password_hash::{rand_core::OsRng, PasswordHash, PasswordHasher, PasswordVerifier, SaltString},
    Argon2,
};

pub fn hash_code(code: &str) -> Result<String, ()> {
    let salt = SaltString::generate(&mut OsRng);
    Argon2::default()
        .hash_password(code.as_bytes(), &salt)
        .map(|hash| hash.to_string())
        .map_err(|_| ())
}

/// A share with no stored code accepts any supplied code, including none.
pub fn code_matches(stored_hash: Option<&str>, supplied: Option<&str>) -> bool {
    let Some(stored_hash) = stored_hash else {
        return true;
    };
    let Some(supplied) = supplied.filter(|code| !code.is_empty()) else {
        return false;
    };
    let Ok(parsed) = PasswordHash::new(stored_hash) else {
        return false;
    };
    Argon2::default()
        .verify_password(supplied.as_bytes(), &parsed)
        .is_ok()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn missing_stored_code_matches() {
        assert!(code_matches(None, None));
        assert!(code_matches(None, Some("anything")));
    }

    #[test]
    fn stored_code_matches_only_the_same_value() {
        let hashed = hash_code("extract-1").unwrap();
        assert!(code_matches(Some(&hashed), Some("extract-1")));
        assert!(!code_matches(Some(&hashed), Some("extract-2")));
        assert!(!code_matches(Some(&hashed), None));
        assert!(!code_matches(Some(&hashed), Some("")));
        assert!(!code_matches(Some("not-a-phc-string"), Some("extract-1")));
    }
}
