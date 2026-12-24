//! Facts: one line of JSON for each decision of the opener.

#![forbid(unsafe_code)]

use serde_json::Value;
use std::fs::File;
use std::io::Write;
use std::sync::Mutex;
use std::time::{SystemTime, UNIX_EPOCH};

pub struct Facts(Mutex<File>);

/// The date of a day, counted from 1970-01-01, in the Gregorian calendar.
fn date(days: u64) -> (u64, u64, u64) {
    // The eras of 400 years start on 0000-03-01, which is 719468 days before 1970.
    let z = days + 719_468;
    let era = z / 146_097;
    let day_of_era = z % 146_097;
    let year_of_era =
        (day_of_era - day_of_era / 1460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let month_from_march = (5 * day_of_year + 2) / 153;
    let day = day_of_year - (153 * month_from_march + 2) / 5 + 1;
    let month = if month_from_march < 10 {
        month_from_march + 3
    } else {
        month_from_march - 9
    };
    (year_of_era + era * 400 + (month <= 2) as u64, month, day)
}

/// A time in UTC as RFC 3339 writes it, with milliseconds.
pub fn stamp(millis: u64) -> String {
    let secs = millis / 1000;
    let (year, month, day) = date(secs / 86_400);
    let of_day = secs % 86_400;
    format!(
        "{year:04}-{month:02}-{day:02}T{:02}:{:02}:{:02}.{:03}Z",
        of_day / 3600,
        of_day / 60 % 60,
        of_day % 60,
        millis % 1000
    )
}

/// One fact as one line. The fields keep their order.
pub fn line(time: &str, ev: &str, fields: &[(&str, Value)]) -> String {
    let mut out = format!("{{\"t\":{},\"ev\":{}", Value::from(time), Value::from(ev));
    for (key, value) in fields {
        out.push_str(&format!(",{}:{}", Value::from(*key), value));
    }
    out.push_str("}\n");
    out
}

impl Facts {
    pub fn new(to: File) -> Facts {
        Facts(Mutex::new(to))
    }

    /// Writes one fact with one call, so two facts never mix.
    pub fn write(&self, ev: &str, fields: &[(&str, Value)]) {
        let millis = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map_or(0, |d| d.as_millis() as u64);
        let line = line(&stamp(millis), ev, fields);
        let mut file = self
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        // A reader of facts that is gone does not end the task's network.
        let _ = file.write_all(line.as_bytes());
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn stamps() {
        assert_eq!(stamp(0), "1970-01-01T00:00:00.000Z");
        assert_eq!(stamp(951_782_400_000), "2000-02-29T00:00:00.000Z");
        assert_eq!(stamp(1_798_109_696_789), "2026-12-24T10:54:56.789Z");
        assert_eq!(stamp(4_107_542_399_999), "2100-02-28T23:59:59.999Z");
        assert_eq!(stamp(4_107_542_400_000), "2100-03-01T00:00:00.000Z");
    }

    #[test]
    fn a_fact_is_one_line_of_json() {
        let text = line(
            "2026-12-24T10:00:00.123Z",
            "open",
            &[
                ("dir", "out".into()),
                ("port", 443.into()),
                ("name", "a\"b\n".into()),
                ("addrs", vec!["1.1.1.1"].into()),
            ],
        );
        assert_eq!(text, "{\"t\":\"2026-12-24T10:00:00.123Z\",\"ev\":\"open\",\"dir\":\"out\",\"port\":443,\"name\":\"a\\\"b\\n\",\"addrs\":[\"1.1.1.1\"]}\n");
        let value: Value = serde_json::from_str(&text).unwrap();
        assert_eq!(value["name"], "a\"b\n");
    }
}
