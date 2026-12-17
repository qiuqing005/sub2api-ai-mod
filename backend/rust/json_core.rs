//! Optional Linux x86-64 microkernels. Buffers are borrowed for one call.
//! The Go caller validates the JSON and owns the output and any fallback.
use std::{arch::x86_64::*, panic::catch_unwind, slice};

#[no_mangle]
pub extern "C" fn sub2_json_abi() -> u32 {
    1
}

// Zero is inconclusive. Leave slash parity and every Unicode escape to Go.
#[no_mangle]
pub unsafe extern "C" fn sub2_no_unicode(src: *const u8, len: usize) -> i32 {
    if src.is_null() || len == 0 || len > isize::MAX as usize {
        return 0;
    }
    catch_unwind(|| {
        let data = slice::from_raw_parts(src, len);
        if data[len - 1] == b'\\' {
            return 0;
        }
        let slash = _mm_set1_epi8(b'\\' as i8);
        let u = _mm_set1_epi8(b'u' as i8);
        let mut i = 0;
        // SSE2 is baseline for x86-64. The second load includes the next
        // block's first byte so an escape split at the boundary is visible.
        while i + 16 < len {
            let a = _mm_loadu_si128(src.add(i).cast());
            let b = _mm_loadu_si128(src.add(i + 1).cast());
            let hit = _mm_and_si128(_mm_cmpeq_epi8(a, slash), _mm_cmpeq_epi8(b, u));
            if _mm_movemask_epi8(hit) != 0 {
                return 0;
            }
            i += 16;
        }
        i32::from(!data[i..].windows(2).any(|w| w == br"\u"))
    })
    .unwrap_or(0)
}

// Output capacity is at least the size of the input between quotes. Reading
// and writing exactly one vector is safe even when the next escape shortens
// the output. The unused part is overwritten or excluded by the returned size.
unsafe fn decode(data: &[u8], out: &mut [u8]) -> Option<usize> {
    let mut i = 0;
    let mut n = 0;
    let slash = _mm_set1_epi8(b'\\' as i8);
    let quote = _mm_set1_epi8(b'"' as i8);
    let space = _mm_set1_epi8(0x20);
    let mut non_ascii = false;
    while i < data.len() {
        if i + 16 <= data.len() {
            let block = _mm_loadu_si128(data.as_ptr().add(i).cast());
            let controls = _mm_cmpeq_epi8(_mm_min_epu8(block, space), space);
            let specials = _mm_or_si128(_mm_cmpeq_epi8(block, slash), _mm_cmpeq_epi8(block, quote));
            let normal = _mm_movemask_epi8(_mm_andnot_si128(specials, controls)) as u32;
            non_ascii |= _mm_movemask_epi8(block) != 0;
            _mm_storeu_si128(out.as_mut_ptr().add(n).cast(), block);
            let count = normal.trailing_ones() as usize;
            i += count;
            n += count;
            if count == 16 {
                continue;
            }
        }
        let byte = data[i];
        i += 1;
        out[n] = match byte {
            b'\\' => {
                let escaped = *data.get(i)?;
                i += 1;
                match escaped {
                    b'"' | b'/' | b'\\' => escaped,
                    b'n' => b'\n',
                    b't' => b'\t',
                    b'r' => b'\r',
                    b'b' => 8,
                    b'f' => 12,
                    _ => return None,
                }
            }
            0..=31 | b'"' => return None,
            _ => {
                non_ascii |= byte >= 128;
                byte
            }
        };
        n += 1;
    }
    if non_ascii {
        std::str::from_utf8(&out[..n]).ok()?;
    }
    Some(n)
}

#[no_mangle]
pub unsafe extern "C" fn sub2_unquote(
    src: *const u8,
    len: usize,
    dst: *mut u8,
    capacity: usize,
) -> usize {
    if len < 2 || len > isize::MAX as usize || capacity < len - 2 || src.is_null() || dst.is_null() {
        return usize::MAX;
    }
    catch_unwind(|| {
        let s = slice::from_raw_parts(src, len);
        if s[0] != b'"' || s[len - 1] != b'"' {
            return None;
        }
        decode(&s[1..len - 1], slice::from_raw_parts_mut(dst, len - 2))
    })
    .ok()
    .flatten()
    .unwrap_or(usize::MAX)
}
