//! Facts: one line of JSON for each decision of the opener.

#![forbid(unsafe_code)]

use serde_json::Value;
use std::fs::File;
use std::io::Write;
use std::sync::Mutex;
use std::time::{Instant, SystemTime, UNIX_EPOCH};

/// The rates of the facts of refusals, one for each direction, and the rate of
/// the facts of lookups: this many at once, and this many more in each second.
/// A task or a peer makes a refusal with one packet, and a task makes a lookup
/// with one datagram, so without a rate they fill the disk of the host. The
/// rates are apart: a program makes lookups by the hundred in its ordinary
/// work, and they take no name of a refusal from the facts, and the refusals
/// of peers take none of the task's. An opening of TCP costs the task or a
/// peer a connection, and the facts of that opening and of its close have no
/// rate.
const BURST: f64 = 50.0;
const EACH_SECOND: f64 = 10.0;
/// The rate of the facts of UDP flows, their opens and closes together: one
/// rate for each direction. A flow costs one datagram, and a peer outside
/// sends it under any source. With a rate of its own, the task's flows stay
/// in the facts beside any number of peers.
pub const FLOW_BURST: f64 = 100.0;
const FLOW_EACH_SECOND: f64 = 20.0;

pub struct Facts(Mutex<State>);

/// A count of facts that refills with the time.
struct Rate {
    burst: f64,
    each_second: f64,
    /// The facts that the rate still permits, and the moment of that count.
    permitted: f64,
    counted: Instant,
    /// The facts that the rate left out since the last fact that counted them.
    left_out: u64,
}

impl Rate {
    fn new(burst: f64, each_second: f64) -> Rate {
        Rate {
            burst,
            each_second,
            permitted: burst,
            counted: Instant::now(),
            left_out: 0,
        }
    }

    /// Takes one fact from the rate, or counts it as left out.
    fn permits(&mut self) -> bool {
        let now = Instant::now();
        let gained = now.duration_since(self.counted).as_secs_f64() * self.each_second;
        self.permitted = (self.permitted + gained).min(self.burst);
        self.counted = now;
        if self.permitted < 1.0 {
            self.left_out += 1;
            return false;
        }
        self.permitted -= 1.0;
        true
    }
}

struct State {
    to: File,
    /// The rates of the refusals, in the order of `DIRS`.
    refusals: [Rate; 2],
    lookups: Rate,
    /// The rates of the flows, in the order of `DIRS`.
    flows: [Rate; 2],
}

/// The directions of a flow and of a refusal, as their facts have them.
const DIRS: [&str; 2] = ["out", "in"];

/// The place in `DIRS` of the `dir` of a fact. A fact with no `dir` is the
/// task's.
fn side(fields: &[(&str, Value)]) -> usize {
    usize::from(fields.iter().any(|(key, dir)| *key == "dir" && dir == "in"))
}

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

fn now() -> String {
    let millis = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_or(0, |d| d.as_millis() as u64);
    stamp(millis)
}

impl State {
    /// The facts that count what the rates left out, when they left out
    /// some. Each count starts anew.
    fn counts(&mut self) -> String {
        let mut text = String::new();
        for (dir, rate) in DIRS.iter().zip(&mut self.refusals) {
            let refusals = std::mem::take(&mut rate.left_out);
            if refusals > 0 {
                let count = [
                    ("dir", (*dir).into()),
                    ("why", "left-out".into()),
                    ("count", refusals.into()),
                ];
                text.push_str(&line(&now(), "refuse", &count));
            }
        }
        let lookups = std::mem::take(&mut self.lookups.left_out);
        if lookups > 0 {
            let count = [("of", "resolve".into()), ("count", lookups.into())];
            text.push_str(&line(&now(), "left-out", &count));
        }
        for (dir, rate) in DIRS.iter().zip(&mut self.flows) {
            let flows = std::mem::take(&mut rate.left_out);
            if flows > 0 {
                let count = [
                    ("dir", (*dir).into()),
                    ("proto", "udp".into()),
                    ("count", flows.into()),
                ];
                text.push_str(&line(&now(), "left-out", &count));
            }
        }
        text
    }

    /// Writes one fact with one call, so two facts never mix. Before it, a
    /// fact counts what a rate left out.
    fn write(&mut self, ev: &str, fields: &[(&str, Value)]) {
        let mut text = self.counts();
        text.push_str(&line(&now(), ev, fields));
        // A reader of facts that is gone does not end the task's network.
        let _ = self.to.write_all(text.as_bytes());
    }
}

impl Facts {
    pub fn new(to: File) -> Facts {
        Facts(Mutex::new(State {
            to,
            refusals: DIRS.map(|_| Rate::new(BURST, EACH_SECOND)),
            lookups: Rate::new(BURST, EACH_SECOND),
            flows: DIRS.map(|_| Rate::new(FLOW_BURST, FLOW_EACH_SECOND)),
        }))
    }

    fn state(&self) -> std::sync::MutexGuard<'_, State> {
        self.0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    /// Stops the refill of the rates of the flows, so that a test holds
    /// what each rate permits at any speed of the machine.
    #[cfg(test)]
    pub fn stop_the_refill_of_flows(&self) {
        for rate in &mut self.state().flows {
            rate.each_second = 0.0;
        }
    }

    /// Writes the fact of an opening of TCP or of its close.
    pub fn write(&self, ev: &str, fields: &[(&str, Value)]) {
        self.state().write(ev, fields);
    }

    /// Writes the fact of the open or of the close of a UDP flow, when the
    /// rate of its direction permits one. The field `dir` names the
    /// direction. A later fact counts those that the rate leaves out:
    /// `"ev":"left-out","dir":"in","proto":"udp","count":N`.
    pub fn flow(&self, ev: &str, fields: &[(&str, Value)]) {
        let mut state = self.state();
        if state.flows[side(fields)].permits() {
            state.write(ev, fields);
        }
    }

    /// Writes the fact of a refusal or of a lookup, when its rate permits
    /// one: `ev` and `dir` name the rate, so no caller chooses it. A later
    /// fact counts those that a rate leaves out:
    /// `"ev":"refuse","dir":"in","why":"left-out","count":N` for refusals,
    /// where a `refuse-name` counts under `out`, and
    /// `"ev":"left-out","of":"resolve","count":N` for `resolve`.
    pub fn limited(&self, ev: &str, fields: &[(&str, Value)]) {
        let mut state = self.state();
        let rate = if ev == "resolve" {
            &mut state.lookups
        } else {
            &mut state.refusals[side(fields)]
        };
        if rate.permits() {
            state.write(ev, fields);
        }
    }

    /// Writes the counts of the facts that the rates left out, when there
    /// are some. The opener calls this at its end.
    pub fn end(&self) {
        let mut state = self.state();
        let text = state.counts();
        if !text.is_empty() {
            let _ = state.to.write_all(text.as_bytes());
        }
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

    fn facts_in_a_file(tag: &str) -> (Facts, std::path::PathBuf) {
        let path = std::env::temp_dir().join(format!(
            "sealab-tether-test-{}-facts-{tag}",
            std::process::id()
        ));
        (Facts::new(File::create(&path).unwrap()), path)
    }

    fn read(path: &std::path::Path) -> Vec<Value> {
        std::fs::read_to_string(path)
            .unwrap()
            .lines()
            .map(|line| serde_json::from_str(line).unwrap())
            .collect()
    }

    #[test]
    fn refusals_have_a_rate_and_a_fact_counts_those_left_out() {
        let (facts, path) = facts_in_a_file("rate");
        let started = Instant::now();
        const REFUSALS: u64 = 20_000;
        for port in 0..REFUSALS {
            facts.limited(
                "refuse",
                &[("port", port.into()), ("why", "no-allowance".into())],
            );
        }
        // An opening has no rate, and the count stands before it.
        facts.write("open", &[("port", 443.into())]);
        facts.limited("refuse-name", &[("name", "x.test".into())]);
        facts.end();
        let most = BURST + EACH_SECOND * started.elapsed().as_secs_f64() + 1.0;
        let lines = read(&path);
        let _ = std::fs::remove_file(&path);
        let written = lines
            .iter()
            .filter(|fact| fact["ev"] != "open" && fact["why"] != "left-out")
            .count() as u64;
        assert!(
            written >= BURST as u64 && written as f64 <= most,
            "{written}"
        );
        let left_out: u64 = lines
            .iter()
            .filter(|fact| fact["why"] == "left-out")
            .map(|fact| {
                assert_eq!(fact["ev"], "refuse");
                fact["count"].as_u64().unwrap()
            })
            .sum();
        assert_eq!(written + left_out, REFUSALS + 1);
        let open = lines.iter().position(|fact| fact["ev"] == "open").unwrap();
        assert_eq!(lines[open - 1]["why"], "left-out");
        // The file stays small, whatever the task does.
        assert!(lines.len() < 100, "{}", lines.len());
    }

    #[test]
    fn the_flows_have_a_rate_of_their_own_and_a_fact_counts_those_left_out() {
        let (facts, path) = facts_in_a_file("flows");
        let started = Instant::now();
        const FLOWS: u64 = 20_000;
        for port in 0..FLOWS {
            let ev = if port % 2 == 0 { "open" } else { "close" };
            facts.flow(
                ev,
                &[
                    ("dir", "out".into()),
                    ("proto", "udp".into()),
                    ("port", port.into()),
                ],
            );
        }
        let took = started.elapsed().as_secs_f64();
        // The flows take nothing from the rate of refusals, and a connection
        // has no rate.
        for port in 0..50u64 {
            facts.limited("refuse", &[("port", port.into())]);
            facts.write("open", &[("proto", "tcp".into())]);
        }
        facts.end();
        let lines = read(&path);
        let _ = std::fs::remove_file(&path);
        let count = |f: &dyn Fn(&Value) -> bool| lines.iter().filter(|fact| f(fact)).count();
        assert_eq!(count(&|fact| fact["ev"] == "refuse"), 50);
        assert_eq!(count(&|fact| fact["proto"] == "tcp"), 50);
        let written = count(&|fact| fact.get("port").is_some() && fact["proto"] == "udp") as u64;
        assert!(
            written >= 100 && written as f64 <= 101.0 + 20.0 * took,
            "{written} facts of flows in {took} s"
        );
        let left_out: u64 = lines
            .iter()
            .filter(|fact| fact["ev"] == "left-out")
            .map(|fact| {
                assert_eq!(fact["proto"], "udp");
                fact["count"].as_u64().unwrap()
            })
            .sum();
        assert_eq!(written + left_out, FLOWS);
    }

    #[test]
    fn the_flows_of_peers_take_nothing_from_the_rate_of_the_flows_of_the_task() {
        let flows_of = |dir: &str, count: u64, facts: &Facts| {
            for port in 0..count {
                facts.flow(
                    "open",
                    &[
                        ("dir", dir.into()),
                        ("proto", "udp".into()),
                        ("port", port.into()),
                    ],
                );
            }
        };
        for (many, few) in [("in", "out"), ("out", "in")] {
            let (facts, path) = facts_in_a_file(&format!("sides-{many}"));
            flows_of(many, 5_000, &facts);
            flows_of(few, 50, &facts);
            facts.end();
            let lines = read(&path);
            let _ = std::fs::remove_file(&path);
            let opens = |dir: &str| {
                let is = |fact: &&Value| fact["ev"] == "open" && fact["dir"] == dir;
                lines.iter().filter(is).count() as u64
            };
            assert_eq!(opens(few), 50, "{few} beside {many}");
            // The count names the direction of the flows that it counts.
            let left_out: u64 = lines
                .iter()
                .filter(|fact| fact["ev"] == "left-out")
                .map(|fact| {
                    assert_eq!(
                        (&fact["dir"], &fact["proto"]),
                        (&many.into(), &"udp".into())
                    );
                    fact["count"].as_u64().unwrap()
                })
                .sum();
            assert_eq!(opens(many) + left_out, 5_000);
        }
    }

    /// The lines of a file of facts, each without its time.
    fn untimed(path: &std::path::Path) -> Vec<String> {
        std::fs::read_to_string(path)
            .unwrap()
            .lines()
            .map(|line| {
                let (start, rest) = line.split_at("{\"t\":\"".len());
                assert_eq!(start, "{\"t\":\"");
                rest.split_once("\",").unwrap().1.to_string()
            })
            .collect()
    }

    /// The sum of the counts of one kind of fact that the file holds.
    fn counted(lines: &[Value], is: impl Fn(&Value) -> bool) -> u64 {
        lines
            .iter()
            .filter(|fact| is(fact))
            .map(|fact| fact["count"].as_u64().unwrap())
            .sum()
    }

    fn refusals_counted(lines: &[Value]) -> u64 {
        counted(lines, |fact| fact["why"] == "left-out")
    }

    fn lookups_counted(lines: &[Value]) -> u64 {
        counted(lines, |fact| fact["of"] == "resolve")
    }

    #[test]
    fn a_flood_of_lookups_takes_no_fact_from_the_refusals() {
        let (facts, path) = facts_in_a_file("lookups-first");
        const LOOKUPS: u64 = 20_000;
        for id in 0..LOOKUPS {
            facts.limited("resolve", &[("id", id.into())]);
        }
        for port in 0..BURST as u64 {
            let ev = if port % 2 == 0 {
                "refuse"
            } else {
                "refuse-name"
            };
            facts.limited(ev, &[("port", port.into())]);
        }
        facts.end();
        let lines = read(&path);
        let _ = std::fs::remove_file(&path);
        let refused = lines.iter().filter(|fact| fact.get("port").is_some());
        assert_eq!(refused.count(), BURST as usize);
        assert_eq!(refusals_counted(&lines), 0);
        let resolved = lines.iter().filter(|fact| fact.get("id").is_some());
        assert_eq!(resolved.count() as u64 + lookups_counted(&lines), LOOKUPS);
    }

    #[test]
    fn a_flood_of_refusals_takes_no_fact_from_the_lookups() {
        let (facts, path) = facts_in_a_file("refusals-first");
        const REFUSALS: u64 = 20_000;
        for port in 0..REFUSALS {
            let ev = if port % 2 == 0 {
                "refuse"
            } else {
                "refuse-name"
            };
            facts.limited(ev, &[("port", port.into())]);
        }
        for id in 0..BURST as u64 {
            facts.limited("resolve", &[("id", id.into())]);
        }
        facts.end();
        let lines = read(&path);
        let _ = std::fs::remove_file(&path);
        let resolved = lines.iter().filter(|fact| fact.get("id").is_some());
        assert_eq!(resolved.count(), BURST as usize);
        assert_eq!(lookups_counted(&lines), 0);
        let refused = lines.iter().filter(|fact| fact.get("port").is_some());
        assert_eq!(refused.count() as u64 + refusals_counted(&lines), REFUSALS);
    }

    /// The refusals that the facts count for one direction.
    fn refusals_counted_of(lines: &[Value], dir: &str) -> u64 {
        counted(lines, |fact| {
            fact["why"] == "left-out" && fact["ev"] == "refuse" && fact["dir"] == dir
        })
    }

    /// A refusal, as its caller makes it: a `refuse-name` has no `dir`, and
    /// the task makes it.
    fn refusal(facts: &Facts, dir: &str, port: u64) {
        if dir == "out" && port % 2 == 1 {
            facts.limited("refuse-name", &[("port", port.into())]);
        } else {
            facts.limited("refuse", &[("dir", dir.into()), ("port", port.into())]);
        }
    }

    /// A flood of the refusals of one side, and then as many refusals of the
    /// other side as its rate permits at once.
    fn a_flood_of_refusals_beside_a_few(many: &str, few: &str) {
        let (facts, path) = facts_in_a_file(&format!("refusals-{many}"));
        const MANY: u64 = 20_000;
        for port in 0..MANY {
            refusal(&facts, many, port);
        }
        for port in 0..BURST as u64 {
            refusal(&facts, few, MANY + port);
        }
        facts.end();
        let lines = read(&path);
        let _ = std::fs::remove_file(&path);
        let ports = lines.iter().filter_map(|fact| fact["port"].as_u64());
        let (of_few, of_many): (Vec<u64>, Vec<u64>) = ports.partition(|port| *port >= MANY);
        assert_eq!(of_few.len(), BURST as usize, "{few} beside {many}");
        assert_eq!(refusals_counted_of(&lines, few), 0);
        assert_eq!(
            of_many.len() as u64 + refusals_counted_of(&lines, many),
            MANY
        );
    }

    #[test]
    fn a_flood_of_the_refusals_of_peers_takes_no_fact_from_those_of_the_task() {
        a_flood_of_refusals_beside_a_few("in", "out");
    }

    #[test]
    fn a_flood_of_the_refusals_of_the_task_takes_no_fact_from_those_of_peers() {
        a_flood_of_refusals_beside_a_few("out", "in");
    }

    #[test]
    fn each_count_has_its_own_line() {
        let (facts, path) = facts_in_a_file("count-lines");
        // The counts go up by hand: a rate can refill between two facts, and
        // then its count stands in two lines.
        {
            let mut state = facts.state();
            state.refusals[0].left_out = 7;
            state.refusals[1].left_out = 11;
            state.lookups.left_out = 365;
            state.flows[0].left_out = 2;
            state.flows[1].left_out = 3;
        }
        facts.end();
        // Each count starts anew.
        facts.end();
        let text = untimed(&path);
        let _ = std::fs::remove_file(&path);
        assert_eq!(
            text,
            [
                "\"ev\":\"refuse\",\"dir\":\"out\",\"why\":\"left-out\",\"count\":7}",
                "\"ev\":\"refuse\",\"dir\":\"in\",\"why\":\"left-out\",\"count\":11}",
                "\"ev\":\"left-out\",\"of\":\"resolve\",\"count\":365}",
                "\"ev\":\"left-out\",\"dir\":\"out\",\"proto\":\"udp\",\"count\":2}",
                "\"ev\":\"left-out\",\"dir\":\"in\",\"proto\":\"udp\",\"count\":3}",
            ]
        );
    }

    #[test]
    fn a_few_refusals_are_each_a_fact() {
        let (facts, path) = facts_in_a_file("few");
        for port in 0..BURST as u64 {
            facts.limited("refuse", &[("port", port.into())]);
        }
        facts.end();
        let lines = read(&path);
        let _ = std::fs::remove_file(&path);
        assert_eq!(lines.len(), BURST as usize);
        assert!(lines.iter().all(|fact| fact["why"] != "left-out"));
    }
}
