use chrono::{DateTime, Datelike, FixedOffset, Utc};
use image::codecs::gif::GifEncoder;
use image::codecs::jpeg::JpegEncoder;
use image::codecs::png::PngEncoder;
use image::{ColorType, ImageEncoder, RgbaImage};
pub const MAX_PAINT_BYTES: u64 = 32 * 1024 * 1024;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum BodyPlan {
    Stream,
    Paint,
}

pub fn shanghai_day(now: DateTime<Utc>) -> String {
    let offset = FixedOffset::east_opt(8 * 3600).expect("asia/shanghai is utc+8");
    let local = now.with_timezone(&offset);
    format!(
        "{:04}-{:02}-{:02}",
        local.year(),
        local.month(),
        local.day()
    )
}

pub fn watermark_text(username: &str, day: &str) -> String {
    let name: String = username.chars().filter(|ch| *ch != '\r' && *ch != '\n').collect();
    format!("{name} {day}")
}

pub fn media_type(content_type: &str) -> &str {
    content_type
        .split(';')
        .next()
        .unwrap_or("")
        .trim()
}

pub fn is_paintable_type(content_type: &str) -> bool {
    matches!(
        media_type(content_type).to_ascii_lowercase().as_str(),
        "image/png" | "image/jpeg" | "image/gif"
    )
}

pub fn body_plan(content_type: &str, len: Option<u64>) -> BodyPlan {
    if !is_paintable_type(content_type) {
        return BodyPlan::Stream;
    }
    match len {
        Some(n) if n > MAX_PAINT_BYTES => BodyPlan::Stream,
        _ => BodyPlan::Paint,
    }
}

pub fn paint_image(bytes: &[u8], content_type: &str, text: &str) -> Option<Vec<u8>> {
    let kind = media_type(content_type).to_ascii_lowercase();
    let format = match kind.as_str() {
        "image/png" => image::ImageFormat::Png,
        "image/jpeg" => image::ImageFormat::Jpeg,
        "image/gif" => image::ImageFormat::Gif,
        _ => return None,
    };
    if !text_has_ink(text) {
        return None;
    }
    let decoded = image::load_from_memory_with_format(bytes, format).ok()?;
    let mut rgba = decoded.to_rgba8();
    if rgba.width() == 0 || rgba.height() == 0 {
        return None;
    }
    draw_text(&mut rgba, text);
    encode(format, &rgba).ok()
}

fn text_has_ink(text: &str) -> bool {
    text.chars().any(|ch| glyph(ch).iter().any(|row| *row != 0))
}

fn draw_text(image: &mut RgbaImage, text: &str) {
    let width = image.width();
    let height = image.height();
    let mut origin_x: u32 = 0;
    for ch in text.chars() {
        if origin_x >= width {
            break;
        }
        let rows = glyph(ch);
        for (row_index, row) in rows.iter().enumerate() {
            let y = row_index as u32;
            if y >= height {
                break;
            }
            for col in 0..5u32 {
                let x = origin_x + col;
                if x >= width {
                    break;
                }
                if (row >> (4 - col)) & 1 == 1 {
                    image.put_pixel(x, y, image::Rgba([16, 16, 16, 255]));
                }
            }
        }
        origin_x = origin_x.saturating_add(6);
    }
}

fn encode(format: image::ImageFormat, rgba: &RgbaImage) -> image::ImageResult<Vec<u8>> {
    let mut out = Vec::new();
    match format {
        image::ImageFormat::Png => {
            PngEncoder::new(&mut out).write_image(
                rgba.as_raw(),
                rgba.width(),
                rgba.height(),
                ColorType::Rgba8,
            )?;
        }
        image::ImageFormat::Jpeg => {
            let rgb = image::DynamicImage::ImageRgba8(rgba.clone()).to_rgb8();
            JpegEncoder::new_with_quality(&mut out, 90).write_image(
                rgb.as_raw(),
                rgb.width(),
                rgb.height(),
                ColorType::Rgb8,
            )?;
        }
        image::ImageFormat::Gif => {
            GifEncoder::new(&mut out).encode(
                rgba.as_raw(),
                rgba.width(),
                rgba.height(),
                ColorType::Rgba8,
            )?;
        }
        _ => unreachable!("paint_image only encodes png, jpeg, and gif"),
    }
    Ok(out)
}

fn glyph(ch: char) -> [u8; 7] {
    match ch {
        ' ' => [0, 0, 0, 0, 0, 0, 0],
        '-' => [0, 0, 0, 0b01110, 0, 0, 0],
        '_' => [0, 0, 0, 0, 0, 0, 0b11111],
        '.' => [0, 0, 0, 0, 0, 0b01100, 0b01100],
        ':' => [0, 0b01100, 0b01100, 0, 0b01100, 0b01100, 0],
        '/' => [0b00001, 0b00010, 0b00100, 0b01000, 0b10000, 0, 0],
        '0' => [0b01110, 0b10001, 0b10011, 0b10101, 0b11001, 0b10001, 0b01110],
        '1' => [0b00100, 0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110],
        '2' => [0b01110, 0b10001, 0b00001, 0b00010, 0b00100, 0b01000, 0b11111],
        '3' => [0b11110, 0b00001, 0b00001, 0b01110, 0b00001, 0b00001, 0b11110],
        '4' => [0b00010, 0b00110, 0b01010, 0b10010, 0b11111, 0b00010, 0b00010],
        '5' => [0b11111, 0b10000, 0b11110, 0b00001, 0b00001, 0b10001, 0b01110],
        '6' => [0b00110, 0b01000, 0b10000, 0b11110, 0b10001, 0b10001, 0b01110],
        '7' => [0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b01000, 0b01000],
        '8' => [0b01110, 0b10001, 0b10001, 0b01110, 0b10001, 0b10001, 0b01110],
        '9' => [0b01110, 0b10001, 0b10001, 0b01111, 0b00001, 0b00010, 0b01100],
        'A' => [0b01110, 0b10001, 0b10001, 0b11111, 0b10001, 0b10001, 0b10001],
        'B' => [0b11110, 0b10001, 0b10001, 0b11110, 0b10001, 0b10001, 0b11110],
        'C' => [0b01110, 0b10001, 0b10000, 0b10000, 0b10000, 0b10001, 0b01110],
        'D' => [0b11110, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b11110],
        'E' => [0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b11111],
        'F' => [0b11111, 0b10000, 0b10000, 0b11110, 0b10000, 0b10000, 0b10000],
        'G' => [0b01110, 0b10001, 0b10000, 0b10111, 0b10001, 0b10001, 0b01110],
        'H' => [0b10001, 0b10001, 0b10001, 0b11111, 0b10001, 0b10001, 0b10001],
        'I' => [0b01110, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110],
        'J' => [0b00111, 0b00010, 0b00010, 0b00010, 0b00010, 0b10010, 0b01100],
        'K' => [0b10001, 0b10010, 0b10100, 0b11000, 0b10100, 0b10010, 0b10001],
        'L' => [0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b10000, 0b11111],
        'M' => [0b10001, 0b11011, 0b10101, 0b10101, 0b10001, 0b10001, 0b10001],
        'N' => [0b10001, 0b11001, 0b10101, 0b10011, 0b10001, 0b10001, 0b10001],
        'O' => [0b01110, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110],
        'P' => [0b11110, 0b10001, 0b10001, 0b11110, 0b10000, 0b10000, 0b10000],
        'Q' => [0b01110, 0b10001, 0b10001, 0b10001, 0b10101, 0b10010, 0b01101],
        'R' => [0b11110, 0b10001, 0b10001, 0b11110, 0b10100, 0b10010, 0b10001],
        'S' => [0b01111, 0b10000, 0b10000, 0b01110, 0b00001, 0b00001, 0b11110],
        'T' => [0b11111, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100],
        'U' => [0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01110],
        'V' => [0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b01010, 0b00100],
        'W' => [0b10001, 0b10001, 0b10001, 0b10101, 0b10101, 0b10101, 0b01010],
        'X' => [0b10001, 0b10001, 0b01010, 0b00100, 0b01010, 0b10001, 0b10001],
        'Y' => [0b10001, 0b10001, 0b01010, 0b00100, 0b00100, 0b00100, 0b00100],
        'Z' => [0b11111, 0b00001, 0b00010, 0b00100, 0b01000, 0b10000, 0b11111],
        'a' => [0, 0, 0b01110, 0b00001, 0b01111, 0b10001, 0b01111],
        'b' => [0b10000, 0b10000, 0b11110, 0b10001, 0b10001, 0b10001, 0b11110],
        'c' => [0, 0, 0b01110, 0b10000, 0b10000, 0b10001, 0b01110],
        'd' => [0b00001, 0b00001, 0b01111, 0b10001, 0b10001, 0b10001, 0b01111],
        'e' => [0, 0, 0b01110, 0b10001, 0b11111, 0b10000, 0b01110],
        'f' => [0b00110, 0b01001, 0b01000, 0b11100, 0b01000, 0b01000, 0b01000],
        'g' => [0, 0, 0b01111, 0b10001, 0b01111, 0b00001, 0b01110],
        'h' => [0b10000, 0b10000, 0b11110, 0b10001, 0b10001, 0b10001, 0b10001],
        'i' => [0b00100, 0, 0b01100, 0b00100, 0b00100, 0b00100, 0b01110],
        'j' => [0b00010, 0, 0b00110, 0b00010, 0b00010, 0b10010, 0b01100],
        'k' => [0b10000, 0b10000, 0b10010, 0b10100, 0b11000, 0b10100, 0b10010],
        'l' => [0b01100, 0b00100, 0b00100, 0b00100, 0b00100, 0b00100, 0b01110],
        'm' => [0, 0, 0b11010, 0b10101, 0b10101, 0b10001, 0b10001],
        'n' => [0, 0, 0b11110, 0b10001, 0b10001, 0b10001, 0b10001],
        'o' => [0, 0, 0b01110, 0b10001, 0b10001, 0b10001, 0b01110],
        'p' => [0, 0, 0b11110, 0b10001, 0b11110, 0b10000, 0b10000],
        'q' => [0, 0, 0b01111, 0b10001, 0b01111, 0b00001, 0b00001],
        'r' => [0, 0, 0b10110, 0b11001, 0b10000, 0b10000, 0b10000],
        's' => [0, 0, 0b01111, 0b10000, 0b01110, 0b00001, 0b11110],
        't' => [0b01000, 0b01000, 0b11100, 0b01000, 0b01000, 0b01001, 0b00110],
        'u' => [0, 0, 0b10001, 0b10001, 0b10001, 0b10011, 0b01101],
        'v' => [0, 0, 0b10001, 0b10001, 0b10001, 0b01010, 0b00100],
        'w' => [0, 0, 0b10001, 0b10001, 0b10101, 0b10101, 0b01010],
        'x' => [0, 0, 0b10001, 0b01010, 0b00100, 0b01010, 0b10001],
        'y' => [0, 0, 0b10001, 0b10001, 0b01111, 0b00001, 0b01110],
        'z' => [0, 0, 0b11111, 0b00010, 0b00100, 0b01000, 0b11111],
        _ => [0b11111, 0b10001, 0b10001, 0b10001, 0b10001, 0b10001, 0b11111],
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;
    use image::{ImageFormat, Rgba};

    fn white(width: u32, height: u32, format: ImageFormat) -> Vec<u8> {
        let image = RgbaImage::from_pixel(width, height, Rgba([255, 255, 255, 255]));
        let mut bytes = Vec::new();
        match format {
            ImageFormat::Png => PngEncoder::new(&mut bytes)
                .write_image(image.as_raw(), width, height, ColorType::Rgba8)
                .unwrap(),
            ImageFormat::Jpeg => {
                let rgb = image::DynamicImage::ImageRgba8(image).to_rgb8();
                JpegEncoder::new_with_quality(&mut bytes, 100)
                    .write_image(rgb.as_raw(), width, height, ColorType::Rgb8)
                    .unwrap();
            }
            ImageFormat::Gif => GifEncoder::new(&mut bytes)
                .encode(image.as_raw(), width, height, ColorType::Rgba8)
                .unwrap(),
            _ => panic!("unsupported fixture"),
        }
        bytes
    }

    fn assert_a_white_pixel_got_darker(original: &[u8], painted: &[u8], format: ImageFormat) {
        let before = image::load_from_memory_with_format(original, format)
            .unwrap()
            .to_rgba8();
        let after = image::load_from_memory_with_format(painted, format)
            .unwrap()
            .to_rgba8();
        assert_eq!(before.dimensions(), after.dimensions());
        let darker = before.pixels().zip(after.pixels()).any(|(src, dst)| {
            src[0] >= 250 && src[1] >= 250 && src[2] >= 250 && (dst[0] < src[0] || dst[1] < src[1] || dst[2] < src[2])
        });
        assert!(darker);
    }

    #[test]
    fn shanghai_day_rolls_at_utc_plus_8() {
        let before = Utc.with_ymd_and_hms(2026, 11, 28, 15, 59, 59).unwrap();
        let after = Utc.with_ymd_and_hms(2026, 11, 28, 16, 0, 0).unwrap();
        assert_eq!(shanghai_day(before), "2026-11-28");
        assert_eq!(shanghai_day(after), "2026-11-29");
    }

    #[test]
    fn watermark_text_strips_cr_and_lf_only() {
        assert_eq!(
            watermark_text("user\r\nb", "2026-11-29"),
            "userb 2026-11-29"
        );
    }

    #[test]
    fn non_image_bytes_stay_put() {
        let original = b"hello storage".to_vec();
        assert!(paint_image(&original, "text/plain", "user-b 2026-11-29").is_none());
        assert!(paint_image(&original, "image/webp", "user-b 2026-11-29").is_none());
        assert_eq!(body_plan("text/plain", Some(12)), BodyPlan::Stream);
    }

    #[test]
    fn png_darkens_a_white_pixel_and_keeps_the_same_format() {
        let original = white(32, 16, ImageFormat::Png);
        let painted = paint_image(&original, "image/png", "user-b 2026-11-29").unwrap();
        assert_ne!(painted, original);
        assert_a_white_pixel_got_darker(&original, &painted, ImageFormat::Png);
    }

    #[test]
    fn jpeg_and_gif_darken_a_white_pixel() {
        for (format, content_type) in [
            (ImageFormat::Jpeg, "image/jpeg"),
            (ImageFormat::Gif, "image/gif"),
        ] {
            let original = white(32, 16, format);
            let painted = paint_image(&original, content_type, "X").unwrap();
            assert_ne!(painted, original);
            assert_a_white_pixel_got_darker(&original, &painted, format);
        }
    }

    #[test]
    fn content_type_parameters_still_paint_png() {
        let original = white(16, 16, ImageFormat::Png);
        let painted = paint_image(&original, "image/png; charset=binary", "X").unwrap();
        assert_a_white_pixel_got_darker(&original, &painted, ImageFormat::Png);
    }

    #[test]
    fn images_above_32_mib_are_not_painted() {
        assert_eq!(
            body_plan("image/png", Some(MAX_PAINT_BYTES)),
            BodyPlan::Paint
        );
        assert_eq!(
            body_plan("image/jpeg", Some(MAX_PAINT_BYTES + 1)),
            BodyPlan::Stream
        );
        assert_eq!(body_plan("image/gif", None), BodyPlan::Paint);
        assert_eq!(
            body_plan("image/png; charset=binary", Some(MAX_PAINT_BYTES + 1)),
            BodyPlan::Stream
        );
    }
}
