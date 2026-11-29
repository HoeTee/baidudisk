use std::fs::File;
use std::io::{self, Read, Seek, SeekFrom, Write};
use std::path::Path;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::Instant;

use baidudisk_unzip::{
    extract_to_file, list_archive, ArchiveError, ArchiveFormat, Limits, MAX_ARCHIVE_BYTES,
};

#[test]
fn zip64_small_fixture_round_trips() {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("small.zip");
    let len = write_zip64(&path, 128, 3).unwrap();
    let file = File::open(&path).unwrap();
    let listing = list_archive(ArchiveFormat::Zip, file, len, &Limits::PRODUCTION).unwrap();
    assert_eq!(listing.file_count, 4);
    assert_eq!(listing.entries[0].uncompressed_bytes, 128);
    let file = File::open(&path).unwrap();
    let dest = dir.path().join("tiny.txt");
    let extracted = extract_to_file(
        ArchiveFormat::Zip,
        file,
        len,
        1,
        &dest,
        &Limits::PRODUCTION,
    )
    .unwrap();
    assert_eq!(extracted.bytes, 1);
    assert_eq!(std::fs::read(dest).unwrap(), b"x");
}

#[test]
fn sparse_file_one_byte_over_16gib_is_refused_without_reading() {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join("over-limit.bin");
    let file = File::create(&path).unwrap();
    file.set_len(MAX_ARCHIVE_BYTES + 1).unwrap();
    let meta = file.metadata().unwrap();
    assert_eq!(meta.len(), MAX_ARCHIVE_BYTES + 1);
    let counter = Arc::new(AtomicU64::new(0));
    let reader = CountRead {
        file: File::open(&path).unwrap(),
        read: Arc::clone(&counter),
    };
    let error = list_archive(
        ArchiveFormat::Zip,
        reader,
        meta.len(),
        &Limits::PRODUCTION,
    )
    .unwrap_err();
    assert!(matches!(
        error,
        ArchiveError::ArchiveTooLarge {
            size,
            limit: MAX_ARCHIVE_BYTES
        } if size == MAX_ARCHIVE_BYTES + 1
    ));
    assert_eq!(counter.load(Ordering::SeqCst), 0);
}

#[test]
#[ignore = "writes a real 16 GiB ZIP64 archive"]
fn zip_size_boundary_16gib() {
    run_zip_case("zip-16gib", 1, MAX_ARCHIVE_BYTES);
}

#[test]
#[ignore = "writes a real 16 GiB ZIP64 archive with 5000 files"]
fn zip_count_and_size_boundary_together() {
    run_zip_case("zip-5000-16gib", 4999, MAX_ARCHIVE_BYTES);
}

#[test]
fn rar_streams_a_path_source() {
    let dir = tempfile::tempdir().unwrap();
    let payload = dir.path().join("payload.bin");
    std::fs::write(&payload, b"hello-rar").unwrap();
    let out = dir.path().join("sample.rar");
    write_stored_rar(&out, &payload, 0).unwrap();
    let bytes = std::fs::read(&out).unwrap();
    let listing = list_archive(
        ArchiveFormat::Rar,
        std::io::Cursor::new(bytes.clone()),
        bytes.len() as u64,
        &Limits::PRODUCTION,
    )
    .unwrap();
    assert_eq!(listing.file_count, 1);
    let dest = dir.path().join("out.bin");
    extract_to_file(
        ArchiveFormat::Rar,
        std::io::Cursor::new(bytes),
        listing.archive_bytes,
        0,
        &dest,
        &Limits::PRODUCTION,
    )
    .unwrap();
    assert_eq!(std::fs::read(dest).unwrap(), b"hello-rar");
}

#[test]
#[ignore = "writes a real stored RAR near 16 GiB"]
fn rar_size_boundary_16gib() {
    run_rar_case("rar-16gib", 1);
}

#[test]
#[ignore = "writes a real stored RAR near 16 GiB with 5000 files"]
fn rar_count_and_size_boundary_together() {
    run_rar_case("rar-5000-16gib", 4999);
}

fn write_stored_rar(out: &Path, payload: &Path, tiny_files: u32) -> io::Result<()> {
    let mut builder = rars::Builder::new(rars::ArchiveVersion::Rar50).store(true);
    for index in 0..tiny_files {
        builder
            .add_bytes(format!("t{index:04}").into_bytes(), b"x".to_vec(), None, None)
            .map_err(|error| io::Error::other(error.to_string()))?;
    }
    builder
        .add_source(
            b"b.bin".to_vec(),
            rars::EntrySource::from_path(payload),
            None,
            None,
        )
        .map_err(|error| io::Error::other(error.to_string()))?;
    let mut file = File::create(out)?;
    let resources = rars::WriterResources::new(64 * 1024 * 1024);
    builder
        .write_to(&mut file, &resources, None)
        .map_err(|error| io::Error::other(error.to_string()))?;
    file.flush()?;
    Ok(())
}

fn run_rar_case(label: &str, tiny_files: u32) {
    let dir = tempfile::tempdir().unwrap();
    let probe_payload = dir.path().join("probe.bin");
    std::fs::write(&probe_payload, [0u8; 1024]).unwrap();
    let probe_rar = dir.path().join("probe.rar");
    write_stored_rar(&probe_rar, &probe_payload, tiny_files).unwrap();
    let probe_len = probe_rar.metadata().unwrap().len();
    let overhead = probe_len - 1024;
    let mut payload_len = MAX_ARCHIVE_BYTES.saturating_sub(overhead);
    let payload = dir.path().join("payload.bin");
    let archive = dir.path().join(format!("{label}.rar"));
    let started = Instant::now();
    let mut final_len = 0u64;
    for _ in 0..3 {
        let file = File::create(&payload).unwrap();
        file.set_len(payload_len).unwrap();
        write_stored_rar(&archive, &payload, tiny_files).unwrap();
        final_len = archive.metadata().unwrap().len();
        if final_len == MAX_ARCHIVE_BYTES {
            break;
        }
        if final_len < MAX_ARCHIVE_BYTES {
            payload_len += MAX_ARCHIVE_BYTES - final_len;
        } else {
            payload_len = payload_len.saturating_sub(final_len - MAX_ARCHIVE_BYTES);
        }
    }
    let wrote = started.elapsed();
    assert!(
        final_len <= MAX_ARCHIVE_BYTES && MAX_ARCHIVE_BYTES - final_len <= 64,
        "{label} landed at {final_len}, ceiling {MAX_ARCHIVE_BYTES}"
    );
    let counter = Arc::new(AtomicU64::new(0));
    let reader = CountRead {
        file: File::open(&archive).unwrap(),
        read: Arc::clone(&counter),
    };
    let listed = Instant::now();
    let listing = list_archive(
        ArchiveFormat::Rar,
        reader,
        final_len,
        &Limits::PRODUCTION,
    )
    .unwrap_or_else(|error| panic!("{label} list failed: {error}"));
    let list_elapsed = listed.elapsed();
    assert_eq!(listing.file_count, u64::from(tiny_files) + 1);
    let read = counter.load(Ordering::SeqCst);
    println!(
        "UNZIP_EVIDENCE {{\"case\":\"{label}\",\"archive_bytes\":{final_len},\"ceiling_bytes\":{MAX_ARCHIVE_BYTES},\"bytes_under_ceiling\":{},\"file_count\":{},\"bytes_read_while_listing\":{read},\"write_ms\":{},\"list_ms\":{},\"concurrency\":1}}",
        MAX_ARCHIVE_BYTES - final_len,
        listing.file_count,
        wrote.as_millis(),
        list_elapsed.as_millis()
    );
    let tiny = listing
        .entries
        .iter()
        .find(|entry| entry.name.contains("t0000"))
        .expect("tiny member");
    let dest = dir.path().join("one.txt");
    extract_to_file(
        ArchiveFormat::Rar,
        File::open(&archive).unwrap(),
        final_len,
        tiny.index,
        &dest,
        &Limits::PRODUCTION,
    )
    .unwrap();
    assert_eq!(std::fs::read(dest).unwrap(), b"x");
}

fn run_zip_case(label: &str, tiny_files: u32, target_len: u64) {
    let dir = tempfile::tempdir().unwrap();
    let path = dir.path().join(format!("{label}.zip"));
    let started = Instant::now();
    let len = write_zip64(&path, 0, tiny_files).expect("probe headers");
    let overhead = len;
    assert!(overhead < target_len);
    let payload = target_len - overhead;
    let len = write_zip64(&path, payload, tiny_files).expect("write archive");
    let wrote = started.elapsed();
    assert_eq!(len, target_len, "{label} archive length");
    let counter = Arc::new(AtomicU64::new(0));
    let reader = CountRead {
        file: File::open(&path).unwrap(),
        read: Arc::clone(&counter),
    };
    let listed = Instant::now();
    let listing = list_archive(ArchiveFormat::Zip, reader, len, &Limits::PRODUCTION)
        .unwrap_or_else(|error| panic!("{label} list failed: {error}"));
    let list_elapsed = listed.elapsed();
    assert_eq!(listing.file_count, u64::from(tiny_files) + 1);
    assert_eq!(listing.entries[0].uncompressed_bytes, payload);
    let read = counter.load(Ordering::SeqCst);
    println!(
        "UNZIP_EVIDENCE {{\"case\":\"{label}\",\"archive_bytes\":{len},\"file_count\":{},\"bytes_read_while_listing\":{read},\"write_ms\":{},\"list_ms\":{},\"concurrency\":1}}",
        listing.file_count,
        wrote.as_millis(),
        list_elapsed.as_millis()
    );
    assert!(
        read < 64 * 1024 * 1024,
        "{label} listing read {read} bytes of a {len} byte archive"
    );
    let dest = dir.path().join("one.txt");
    let reader = File::open(&path).unwrap();
    let extracted = extract_to_file(
        ArchiveFormat::Zip,
        reader,
        len,
        1,
        &dest,
        &Limits::PRODUCTION,
    )
    .unwrap();
    assert_eq!(std::fs::read(dest).unwrap(), b"x");
    assert_eq!(extracted.bytes, 1);
}

fn write_zip64(path: &Path, payload_len: u64, tiny_files: u32) -> io::Result<u64> {
    let mut out = File::create(path)?;
    let big_name = b"b.bin";
    write_local(&mut out, big_name, 0, payload_len, payload_len)?;
    let big_local = 30 + big_name.len() as u64 + 20;
    let mut left = payload_len;
    let zeros = vec![0u8; 1024 * 1024];
    while left > 0 {
        let n = (left as usize).min(zeros.len());
        out.write_all(&zeros[..n])?;
        left -= n as u64;
    }
    let tiny_crc = crc32(b"x");
    let mut tiny_offset = big_local + payload_len;
    let mut cd = Vec::new();
    cd.extend(cd_entry(big_name, 0, payload_len, payload_len, 0));
    for index in 0..tiny_files {
        let name = format!("t{index:04}");
        write_local(&mut out, name.as_bytes(), tiny_crc, 1, 1)?;
        out.write_all(b"x")?;
        cd.extend(cd_entry(name.as_bytes(), tiny_crc, 1, 1, tiny_offset));
        tiny_offset += 30 + name.len() as u64 + 20 + 1;
    }
    let cd_offset = tiny_offset;
    out.write_all(&cd)?;
    write_zip64_end(&mut out, u64::from(tiny_files) + 1, cd.len() as u64, cd_offset)?;
    out.flush()?;
    Ok(out.metadata()?.len())
}

fn write_local(out: &mut File, name: &[u8], crc: u32, compressed: u64, uncompressed: u64) -> io::Result<()> {
    out.write_all(&0x04034b50u32.to_le_bytes())?;
    out.write_all(&45u16.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    out.write_all(&crc.to_le_bytes())?;
    out.write_all(&0xffffffffu32.to_le_bytes())?;
    out.write_all(&0xffffffffu32.to_le_bytes())?;
    out.write_all(&(name.len() as u16).to_le_bytes())?;
    out.write_all(&20u16.to_le_bytes())?;
    out.write_all(name)?;
    out.write_all(&1u16.to_le_bytes())?;
    out.write_all(&16u16.to_le_bytes())?;
    out.write_all(&uncompressed.to_le_bytes())?;
    out.write_all(&compressed.to_le_bytes())?;
    Ok(())
}

fn cd_entry(name: &[u8], crc: u32, compressed: u64, uncompressed: u64, offset: u64) -> Vec<u8> {
    let mut entry = Vec::with_capacity(46 + name.len() + 28);
    entry.extend_from_slice(&0x02014b50u32.to_le_bytes());
    entry.extend_from_slice(&45u16.to_le_bytes());
    entry.extend_from_slice(&45u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&crc.to_le_bytes());
    entry.extend_from_slice(&0xffffffffu32.to_le_bytes());
    entry.extend_from_slice(&0xffffffffu32.to_le_bytes());
    entry.extend_from_slice(&(name.len() as u16).to_le_bytes());
    entry.extend_from_slice(&28u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&0u16.to_le_bytes());
    entry.extend_from_slice(&0u32.to_le_bytes());
    entry.extend_from_slice(&0xffffffffu32.to_le_bytes());
    entry.extend(name);
    entry.extend_from_slice(&1u16.to_le_bytes());
    entry.extend_from_slice(&24u16.to_le_bytes());
    entry.extend_from_slice(&uncompressed.to_le_bytes());
    entry.extend_from_slice(&compressed.to_le_bytes());
    entry.extend_from_slice(&offset.to_le_bytes());
    entry
}

fn write_zip64_end(out: &mut File, entries: u64, cd_size: u64, cd_offset: u64) -> io::Result<()> {
    out.write_all(&0x06064b50u32.to_le_bytes())?;
    out.write_all(&44u64.to_le_bytes())?;
    out.write_all(&45u16.to_le_bytes())?;
    out.write_all(&45u16.to_le_bytes())?;
    out.write_all(&0u32.to_le_bytes())?;
    out.write_all(&0u32.to_le_bytes())?;
    out.write_all(&entries.to_le_bytes())?;
    out.write_all(&entries.to_le_bytes())?;
    out.write_all(&cd_size.to_le_bytes())?;
    out.write_all(&cd_offset.to_le_bytes())?;
    let zip64_offset = cd_offset + cd_size;
    out.write_all(&0x07064b50u32.to_le_bytes())?;
    out.write_all(&0u32.to_le_bytes())?;
    out.write_all(&zip64_offset.to_le_bytes())?;
    out.write_all(&1u32.to_le_bytes())?;
    out.write_all(&0x06054b50u32.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    out.write_all(&0xffffu16.to_le_bytes())?;
    out.write_all(&0xffffu16.to_le_bytes())?;
    out.write_all(&0xffffffffu32.to_le_bytes())?;
    out.write_all(&0xffffffffu32.to_le_bytes())?;
    out.write_all(&0u16.to_le_bytes())?;
    Ok(())
}

fn crc32(data: &[u8]) -> u32 {
    let mut crc = 0xffff_ffffu32;
    for byte in data {
        crc ^= u32::from(*byte);
        for _ in 0..8 {
            let mask = (crc & 1).wrapping_neg();
            crc = (crc >> 1) ^ (0xedb8_8320 & mask);
        }
    }
    !crc
}

struct CountRead {
    file: File,
    read: Arc<AtomicU64>,
}

impl Read for CountRead {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        let n = self.file.read(buf)?;
        self.read.fetch_add(n as u64, Ordering::SeqCst);
        Ok(n)
    }
}

impl Seek for CountRead {
    fn seek(&mut self, pos: SeekFrom) -> io::Result<u64> {
        self.file.seek(pos)
    }
}
