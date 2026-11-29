use std::fs::File;
use std::io::{self, Read, Seek, Write};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::Arc;

use serde::Serialize;
use thiserror::Error;

pub const MAX_ARCHIVE_BYTES: u64 = 16 * 1024 * 1024 * 1024;
pub const MAX_FILES: u64 = 5_000;
pub const MAX_RECORDS: u64 = 20_000;
pub const MAX_ENTRY_UNCOMPRESSED: u64 = MAX_ARCHIVE_BYTES;
const MAX_DECLARED_RATIO: u64 = 20_000;

#[derive(Debug, Clone, Copy)]
pub struct Limits {
    pub max_archive_bytes: u64,
    pub max_files: u64,
    pub max_records: u64,
    pub max_entry_uncompressed: u64,
}

impl Limits {
    pub const PRODUCTION: Self = Self {
        max_archive_bytes: MAX_ARCHIVE_BYTES,
        max_files: MAX_FILES,
        max_records: MAX_RECORDS,
        max_entry_uncompressed: MAX_ENTRY_UNCOMPRESSED,
    };
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize)]
#[serde(rename_all = "snake_case")]
pub enum ArchiveFormat {
    Zip,
    Rar,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct ListedEntry {
    pub index: u32,
    pub name: String,
    pub uncompressed_bytes: u64,
    pub compressed_bytes: u64,
    pub is_directory: bool,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Listing {
    pub format: ArchiveFormat,
    pub archive_bytes: u64,
    pub file_count: u64,
    pub entries: Vec<ListedEntry>,
}

#[derive(Debug)]
pub struct ExtractedFile {
    pub name: String,
    pub path: PathBuf,
    pub bytes: u64,
}

#[derive(Debug, Error)]
pub enum ArchiveError {
    #[error("unauthorized")]
    Unauthorized,
    #[error("forbidden")]
    Forbidden,
    #[error("not found")]
    NotFound,
    #[error("unsupported archive")]
    Unsupported,
    #[error("encrypted archive")]
    Encrypted,
    #[error("archive is {size} bytes, limit is {limit}")]
    ArchiveTooLarge { size: u64, limit: u64 },
    #[error("archive has {count} files, limit is {limit}")]
    TooManyFiles { count: u64, limit: u64 },
    #[error("unsafe archive path")]
    PathTraversal,
    #[error("symlink entries are refused")]
    Symlink,
    #[error("resource limit: {0}")]
    ResourceLimit(&'static str),
    #[error("entry not found")]
    EntryNotFound,
    #[error("entry is a directory")]
    Directory,
    #[error("entry uncompressed size {size} exceeds {limit}")]
    EntryTooLarge { size: u64, limit: u64 },
    #[error("upstream status {0}")]
    Upstream(u16),
    #[error("archive read failed")]
    Read,
}

pub fn check_archive_len(archive_bytes: u64, limits: &Limits) -> Result<(), ArchiveError> {
    if archive_bytes > limits.max_archive_bytes {
        Err(ArchiveError::ArchiveTooLarge {
            size: archive_bytes,
            limit: limits.max_archive_bytes,
        })
    } else {
        Ok(())
    }
}

pub fn list_archive<R>(
    format: ArchiveFormat,
    reader: R,
    archive_bytes: u64,
    limits: &Limits,
) -> Result<Listing, ArchiveError>
where
    R: Read + Seek + Send + 'static,
{
    check_archive_len(archive_bytes, limits)?;
    match format {
        ArchiveFormat::Zip => list_zip(reader, archive_bytes, limits),
        ArchiveFormat::Rar => list_rar(reader, archive_bytes, limits),
    }
}

pub fn extract_to_file<R>(
    format: ArchiveFormat,
    reader: R,
    archive_bytes: u64,
    index: u32,
    destination: &Path,
    limits: &Limits,
) -> Result<ExtractedFile, ArchiveError>
where
    R: Read + Seek + Send + 'static,
{
    check_archive_len(archive_bytes, limits)?;
    match format {
        ArchiveFormat::Zip => extract_zip(reader, archive_bytes, index, destination, limits),
        ArchiveFormat::Rar => extract_rar(reader, archive_bytes, index, destination, limits),
    }
}

pub fn detect_format(file_name: &str, magic: &[u8]) -> Result<ArchiveFormat, ArchiveError> {
    let lower = file_name.rsplit('.').next().unwrap_or("").to_ascii_lowercase();
    let by_name = match lower.as_str() {
        "zip" => Some(ArchiveFormat::Zip),
        "rar" => Some(ArchiveFormat::Rar),
        _ => None,
    };
    let by_magic = if magic.starts_with(b"PK\x03\x04")
        || magic.starts_with(b"PK\x05\x06")
        || magic.starts_with(b"PK\x07\x08")
    {
        Some(ArchiveFormat::Zip)
    } else if magic.starts_with(b"Rar!\x1a\x07") {
        Some(ArchiveFormat::Rar)
    } else {
        None
    };
    match (by_name, by_magic) {
        (Some(name), Some(magic)) if name == magic => Ok(name),
        _ => Err(ArchiveError::Unsupported),
    }
}

fn list_zip<R: Read + Seek>(
    reader: R,
    archive_bytes: u64,
    limits: &Limits,
) -> Result<Listing, ArchiveError> {
    let mut archive = zip::ZipArchive::new(reader).map_err(map_zip)?;
    if archive.len() as u64 > limits.max_records {
        return Err(ArchiveError::TooManyFiles {
            count: archive.len() as u64,
            limit: limits.max_records,
        });
    }
    let mut scan = Scan::new(*limits);
    for index in 0..archive.len() {
        let file = archive.by_index(index).map_err(map_zip)?;
        let raw_name = file.name_raw();
        scan.push(Member {
            index,
            name_bytes: raw_name,
            display: file.name(),
            uncompressed: file.size(),
            compressed: file.compressed_size(),
            is_directory: file.is_dir() || file.name().ends_with('/'),
            encrypted: file.encrypted(),
            symlink: file.is_symlink(),
        })?;
    }
    scan.finish(ArchiveFormat::Zip, archive_bytes)
}

fn extract_zip<R: Read + Seek>(
    reader: R,
    archive_bytes: u64,
    index: u32,
    destination: &Path,
    limits: &Limits,
) -> Result<ExtractedFile, ArchiveError> {
    let mut archive = zip::ZipArchive::new(reader).map_err(map_zip)?;
    if archive.len() as u64 > limits.max_records {
        return Err(ArchiveError::TooManyFiles {
            count: archive.len() as u64,
            limit: limits.max_records,
        });
    }
    let mut scan = Scan::new(*limits);
    for entry_index in 0..archive.len() {
        let file = archive.by_index(entry_index).map_err(map_zip)?;
        scan.push(Member {
            index: entry_index,
            name_bytes: file.name_raw(),
            display: file.name(),
            uncompressed: file.size(),
            compressed: file.compressed_size(),
            is_directory: file.is_dir() || file.name().ends_with('/'),
            encrypted: file.encrypted(),
            symlink: file.is_symlink(),
        })?;
    }
    let entry = selected(&scan, index)?;
    let mut file = archive.by_index(index as usize).map_err(map_zip)?;
    let mut output = File::create(destination).map_err(|_| ArchiveError::Read)?;
    let written = copy_capped(&mut file, &mut output, entry.uncompressed_bytes)?;
    finish_extract(destination, entry, written, archive_bytes)
}

fn list_rar<R>(reader: R, archive_bytes: u64, limits: &Limits) -> Result<Listing, ArchiveError>
where
    R: Read + Seek + Send + 'static,
{
    let archive = rars::ArchiveReader::read_reader(reader).map_err(|_| ArchiveError::Read)?;
    scan_rar(&archive, limits)?.finish(ArchiveFormat::Rar, archive_bytes)
}

fn extract_rar<R>(
    reader: R,
    archive_bytes: u64,
    index: u32,
    destination: &Path,
    limits: &Limits,
) -> Result<ExtractedFile, ArchiveError>
where
    R: Read + Seek + Send + 'static,
{
    let archive = rars::ArchiveReader::read_reader(reader).map_err(|_| ArchiveError::Read)?;
    let scan = scan_rar(&archive, limits)?;
    let entry = selected(&scan, index)?;
    let wrote = Arc::new(AtomicBool::new(false));
    let wrote_flag = Arc::clone(&wrote);
    let dest = destination.to_path_buf();
    let cap = entry.uncompressed_bytes;
    let options =
        rars::ArchiveReadOptions::new().with_solid_skip_budget(limits.max_entry_uncompressed);
    let mut seen = 0u32;
    archive
        .extract_with_control(options, move |member| {
            let current = seen;
            seen += 1;
            if current < index {
                return Ok(rars::ExtractionDecision::Skip);
            }
            if current > index {
                return Ok(rars::ExtractionDecision::Stop);
            }
            if member.meta.is_directory
                || member.meta.is_encrypted
                || rar_symlink(&member.meta)
            {
                return Ok(rars::ExtractionDecision::Stop);
            }
            wrote_flag.store(true, Ordering::SeqCst);
            Ok(rars::ExtractionDecision::Extract(Box::new(CapWriter::create(
                dest.clone(),
                cap,
            ))))
        })
        .map_err(|_| ArchiveError::ResourceLimit("rar extract"))?;
    if !wrote.load(Ordering::SeqCst) {
        return Err(ArchiveError::EntryNotFound);
    }
    let written = std::fs::metadata(destination)
        .map(|meta| meta.len())
        .unwrap_or(0);
    finish_extract(destination, entry, written, archive_bytes)
}

fn rar_symlink(meta: &rars::ArchiveMemberMeta) -> bool {
    if meta.is_redirection {
        return true;
    }
    meta.family == rars::ArchiveFamily::Rar15To40
        && meta.attr_source() == rars::AttrSource::Unix
        && meta.file_attr & !0o7777 == 0o120000
        && !meta.is_directory
}

fn scan_rar(archive: &rars::Archive, limits: &Limits) -> Result<Scan, ArchiveError> {
    let mut scan = Scan::new(*limits);
    for (index, member) in archive.members().enumerate() {
        let meta = &member.meta;
        scan.push(Member {
            index,
            name_bytes: &meta.name,
            display: &meta.name_lossy(),
            uncompressed: meta.unpacked_size,
            compressed: meta.packed_size,
            is_directory: meta.is_directory,
            encrypted: meta.is_encrypted,
            symlink: rar_symlink(meta),
        })?;
    }
    Ok(scan)
}

fn selected(scan: &Scan, index: u32) -> Result<ListedEntry, ArchiveError> {
    let entry = scan
        .entries
        .iter()
        .find(|entry| entry.index == index)
        .cloned()
        .ok_or(ArchiveError::EntryNotFound)?;
    if entry.is_directory {
        return Err(ArchiveError::Directory);
    }
    if entry.uncompressed_bytes > scan.limits.max_entry_uncompressed {
        return Err(ArchiveError::EntryTooLarge {
            size: entry.uncompressed_bytes,
            limit: scan.limits.max_entry_uncompressed,
        });
    }
    if entry.compressed_bytes > 0
        && entry.uncompressed_bytes > entry.compressed_bytes.saturating_mul(MAX_DECLARED_RATIO)
    {
        return Err(ArchiveError::ResourceLimit("compression ratio"));
    }
    Ok(entry)
}

fn finish_extract(
    destination: &Path,
    entry: ListedEntry,
    written: u64,
    _archive_bytes: u64,
) -> Result<ExtractedFile, ArchiveError> {
    if written != entry.uncompressed_bytes {
        let _ = std::fs::remove_file(destination);
        return Err(ArchiveError::ResourceLimit("uncompressed size mismatch"));
    }
    Ok(ExtractedFile {
        name: entry.name,
        path: destination.to_path_buf(),
        bytes: written,
    })
}

struct Member<'a> {
    index: usize,
    name_bytes: &'a [u8],
    display: &'a str,
    uncompressed: u64,
    compressed: u64,
    is_directory: bool,
    encrypted: bool,
    symlink: bool,
}

struct Scan {
    limits: Limits,
    files: u64,
    records: u64,
    entries: Vec<ListedEntry>,
}

impl Scan {
    fn new(limits: Limits) -> Self {
        Self {
            limits,
            files: 0,
            records: 0,
            entries: Vec::new(),
        }
    }

    fn push(&mut self, member: Member<'_>) -> Result<(), ArchiveError> {
        if member.encrypted {
            return Err(ArchiveError::Encrypted);
        }
        if member.symlink {
            return Err(ArchiveError::Symlink);
        }
        check_name(member.name_bytes)?;
        self.records += 1;
        if self.records > self.limits.max_records {
            return Err(ArchiveError::TooManyFiles {
                count: self.records,
                limit: self.limits.max_records,
            });
        }
        if !member.is_directory {
            self.files += 1;
            if self.files > self.limits.max_files {
                return Err(ArchiveError::TooManyFiles {
                    count: self.files,
                    limit: self.limits.max_files,
                });
            }
        }
        let index = u32::try_from(member.index).map_err(|_| ArchiveError::ResourceLimit("index"))?;
        self.entries.push(ListedEntry {
            index,
            name: member.display.replace('\\', "/"),
            uncompressed_bytes: member.uncompressed,
            compressed_bytes: member.compressed,
            is_directory: member.is_directory,
        });
        Ok(())
    }

    fn finish(self, format: ArchiveFormat, archive_bytes: u64) -> Result<Listing, ArchiveError> {
        Ok(Listing {
            format,
            archive_bytes,
            file_count: self.files,
            entries: self.entries,
        })
    }
}

fn check_name(raw: &[u8]) -> Result<(), ArchiveError> {
    if raw.is_empty() || raw.contains(&0) {
        return Err(ArchiveError::PathTraversal);
    }
    if raw[0] == b'/' || raw[0] == b'\\' {
        return Err(ArchiveError::PathTraversal);
    }
    let mut body = raw;
    if body.ends_with(b"/") || body.ends_with(b"\\") {
        body = &body[..body.len() - 1];
    }
    if body.is_empty() {
        return Err(ArchiveError::PathTraversal);
    }
    for segment in body.split(|byte| *byte == b'/' || *byte == b'\\') {
        if segment.is_empty() || segment == b"." || segment == b".." || segment.contains(&b':') {
            return Err(ArchiveError::PathTraversal);
        }
    }
    Ok(())
}

fn map_zip(error: zip::result::ZipError) -> ArchiveError {
    match error {
        zip::result::ZipError::UnsupportedArchive(message)
            if {
                let lower = message.to_ascii_lowercase();
                lower.contains("encrypt") || lower.contains("password")
            } =>
        {
            ArchiveError::Encrypted
        }
        zip::result::ZipError::InvalidPassword => ArchiveError::Encrypted,
        _ => ArchiveError::Read,
    }
}

fn copy_capped<R: Read, W: Write>(
    reader: &mut R,
    writer: &mut W,
    cap: u64,
) -> Result<u64, ArchiveError> {
    let mut capped = CapWriter::new(writer, cap);
    io::copy(reader, &mut capped).map_err(|_| ArchiveError::ResourceLimit("entry copy"))?;
    Ok(capped.written)
}

struct CapWriter<W> {
    inner: W,
    cap: u64,
    written: u64,
}

impl<W> CapWriter<W> {
    fn new(inner: W, cap: u64) -> Self {
        Self {
            inner,
            cap,
            written: 0,
        }
    }
}

struct OwnedCap {
    file: Option<File>,
    path: PathBuf,
    cap: u64,
    written: u64,
}

impl OwnedCap {
    fn create(path: PathBuf, cap: u64) -> Self {
        Self {
            file: None,
            path,
            cap,
            written: 0,
        }
    }
}

impl Write for OwnedCap {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        if self.file.is_none() {
            self.file = Some(File::create(&self.path)?);
        }
        let next = self.written.saturating_add(buf.len() as u64);
        if next > self.cap {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "uncompressed cap",
            ));
        }
        let file = self.file.as_mut().expect("file opened");
        let wrote = file.write(buf)?;
        self.written += wrote as u64;
        Ok(wrote)
    }

    fn flush(&mut self) -> io::Result<()> {
        if let Some(file) = self.file.as_mut() {
            file.flush()?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::check_name;
    use super::ArchiveError;

    #[test]
    fn name_rules_reject_escapes_and_keep_relative_files() {
        assert!(matches!(check_name(b"../evil"), Err(ArchiveError::PathTraversal)));
        assert!(matches!(check_name(b"ok/../../x"), Err(ArchiveError::PathTraversal)));
        assert!(matches!(check_name(b"/etc/passwd"), Err(ArchiveError::PathTraversal)));
        assert!(matches!(check_name(b"C:/windows"), Err(ArchiveError::PathTraversal)));
        assert!(matches!(check_name(b"a\\..\\b"), Err(ArchiveError::PathTraversal)));
        assert!(check_name(b"notes/a.txt").is_ok());
        assert!(check_name(b"dir/").is_ok());
    }
}

impl<W: Write> Write for CapWriter<W> {
    fn write(&mut self, buf: &[u8]) -> io::Result<usize> {
        let next = self.written.saturating_add(buf.len() as u64);
        if next > self.cap {
            return Err(io::Error::new(
                io::ErrorKind::InvalidData,
                "uncompressed cap",
            ));
        }
        let wrote = self.inner.write(buf)?;
        self.written += wrote as u64;
        Ok(wrote)
    }

    fn flush(&mut self) -> io::Result<()> {
        self.inner.flush()
    }
}

impl CapWriter<File> {
    fn create(path: PathBuf, cap: u64) -> OwnedCap {
        OwnedCap::create(path, cap)
    }
}
