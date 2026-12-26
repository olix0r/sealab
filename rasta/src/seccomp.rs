//! The seccomp filter of a process: an allow list, as a program of classic BPF.
//!
//! The program is built here by hand, with no crate. It checks the architecture
//! first, refuses the x32 range of numbers, and then walks the list. A call
//! that the list lacks kills the process. The kernel logs each such kill.

#![forbid(unsafe_code)]

/// One instruction of classic BPF, as `struct sock_filter` holds it.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Insn {
    pub code: u16,
    pub jt: u8,
    pub jf: u8,
    pub k: u32,
}

/// `BPF_LD | BPF_W | BPF_ABS`, `BPF_JMP | BPF_JEQ | BPF_K`, `BPF_JMP | BPF_JGE | BPF_K`,
/// `BPF_ALU | BPF_AND | BPF_K` and `BPF_RET | BPF_K` of `linux/bpf_common.h`.
const LOAD: u16 = 0x20;
const JUMP_EQ: u16 = 0x15;
const JUMP_GE: u16 = 0x35;
const AND: u16 = 0x54;
const RET: u16 = 0x06;

/// The actions of `linux/seccomp.h`.
pub const KILL: u32 = 0x8000_0000;
pub const ALLOW: u32 = 0x7fff_0000;
const ERRNO: u32 = 0x0005_0000;
const ENOSYS: u32 = 38;

/// `AUDIT_ARCH_X86_64` of `linux/audit.h`, and the bit that marks a call of x32.
pub const ARCH_X86_64: u32 = 0xc000_003e;
const X32: u32 = 0x4000_0000;

/// Where `struct seccomp_data` holds the number, the architecture and the arguments.
const AT_NR: u32 = 0;
const AT_ARCH: u32 = 4;
const AT_ARGS: u32 = 16;

/// One condition on an argument of a call. Arguments count from 0.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Arg {
    /// The argument is this value. The kernel reads the argument as an `int`,
    /// so the low 32 bits decide, as they do in the kernel.
    Int(u8, u32),
    /// The low 32 bits, under this mask, are this value.
    Bits(u8, u32, u32),
    /// All 64 bits are zero: a null pointer.
    Null(u8),
}

/// One line of an allow list.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Rule {
    /// The call passes, whatever its arguments.
    Any(i64),
    /// The call passes when its arguments meet each condition of one of these
    /// lists. With other arguments it kills the process.
    When(i64, Vec<Vec<Arg>>),
    /// The call fails with `ENOSYS`, as on a kernel that lacks it.
    Absent(i64),
}

impl Rule {
    pub fn number(&self) -> i64 {
        match self {
            Rule::Any(nr) | Rule::When(nr, _) | Rule::Absent(nr) => *nr,
        }
    }
}

fn insn(code: u16, jt: u8, jf: u8, k: u32) -> Insn {
    Insn { code, jt, jf, k }
}

/// The instructions that test one condition. `jf` of a test is 0 here, and the
/// caller sets it to the distance to the next list.
fn test(arg: Arg) -> Vec<Insn> {
    let low = |n: u8| insn(LOAD, 0, 0, AT_ARGS + 8 * n as u32);
    let high = |n: u8| insn(LOAD, 0, 0, AT_ARGS + 8 * n as u32 + 4);
    match arg {
        Arg::Int(n, value) => vec![low(n), insn(JUMP_EQ, 0, 0, value)],
        Arg::Bits(n, mask, value) => {
            vec![low(n), insn(AND, 0, 0, mask), insn(JUMP_EQ, 0, 0, value)]
        }
        Arg::Null(n) => vec![
            low(n),
            insn(JUMP_EQ, 0, 0, 0),
            high(n),
            insn(JUMP_EQ, 0, 0, 0),
        ],
    }
}

/// The program for an allow list. It fails for a list that the form of a jump
/// cannot hold, and for a number that is listed twice.
pub fn program(rules: &[Rule]) -> Result<Vec<Insn>, String> {
    let mut out = vec![
        insn(LOAD, 0, 0, AT_ARCH),
        insn(JUMP_EQ, 1, 0, ARCH_X86_64),
        insn(RET, 0, 0, KILL),
        insn(LOAD, 0, 0, AT_NR),
        insn(JUMP_GE, 0, 1, X32),
        insn(RET, 0, 0, KILL),
    ];
    for (at, rule) in rules.iter().enumerate() {
        let nr = rule.number();
        if !(0..X32 as i64).contains(&nr) {
            return Err(format!("{nr} is no number of a call"));
        }
        if rules[..at].iter().any(|other| other.number() == nr) {
            return Err(format!("the call {nr} is listed twice"));
        }
        let block = match rule {
            Rule::Any(_) => vec![insn(RET, 0, 0, ALLOW)],
            Rule::Absent(_) => vec![insn(RET, 0, 0, ERRNO | ENOSYS)],
            Rule::When(_, lists) => {
                let mut block = Vec::new();
                for list in lists {
                    let mut one: Vec<Insn> = list.iter().copied().flat_map(test).collect();
                    one.push(insn(RET, 0, 0, ALLOW));
                    let len = one.len();
                    for (i, step) in one.iter_mut().enumerate() {
                        if step.code == JUMP_EQ {
                            step.jf = u8::try_from(len - i - 1)
                                .map_err(|_| format!("the conditions of call {nr} are too many"))?;
                        }
                    }
                    block.extend(one);
                }
                // The number matched and no list did. No later line can match.
                block.push(insn(RET, 0, 0, KILL));
                block
            }
        };
        let skip = u8::try_from(block.len())
            .map_err(|_| format!("the conditions of call {nr} are too many"))?;
        out.push(insn(JUMP_EQ, 0, skip, nr as u32));
        out.extend(block);
    }
    out.push(insn(RET, 0, 0, KILL));
    // `BPF_MAXINSNS` of the kernel.
    if out.len() > 4096 {
        return Err("the filter is longer than the kernel takes".to_string());
    }
    Ok(out)
}

#[cfg(test)]
pub mod tests {
    use super::*;

    /// Runs a program as the kernel does, over one call. It gives the action.
    pub fn run(program: &[Insn], arch: u32, nr: u32, args: [u64; 6]) -> u32 {
        let load = |at: u32| -> u32 {
            match at {
                AT_NR => nr,
                AT_ARCH => arch,
                at if (AT_ARGS..AT_ARGS + 48).contains(&at) && at % 4 == 0 => {
                    let arg = args[((at - AT_ARGS) / 8) as usize];
                    if at % 8 == 0 {
                        arg as u32
                    } else {
                        (arg >> 32) as u32
                    }
                }
                _ => panic!("a load outside the data: {at}"),
            }
        };
        let mut acc = 0u32;
        let mut pc = 0usize;
        loop {
            let step = program[pc];
            pc += 1;
            match step.code {
                LOAD => acc = load(step.k),
                AND => acc &= step.k,
                JUMP_EQ => pc += if acc == step.k { step.jt } else { step.jf } as usize,
                JUMP_GE => pc += if acc >= step.k { step.jt } else { step.jf } as usize,
                RET => return step.k,
                code => panic!("an instruction that the builder never makes: {code}"),
            }
        }
    }

    fn act(rules: &[Rule], nr: u32, args: [u64; 6]) -> u32 {
        run(&program(rules).unwrap(), ARCH_X86_64, nr, args)
    }

    #[test]
    fn the_list_decides() {
        let rules = [Rule::Any(0), Rule::Any(60), Rule::Absent(435)];
        assert_eq!(act(&rules, 0, [0; 6]), ALLOW);
        assert_eq!(act(&rules, 60, [7; 6]), ALLOW);
        assert_eq!(act(&rules, 435, [0; 6]), ERRNO | ENOSYS);
        assert_eq!(act(&rules, 1, [0; 6]), KILL);
        assert_eq!(act(&rules, 59, [0; 6]), KILL);
        // No call passes an empty list.
        for nr in 0..500 {
            assert_eq!(act(&[], nr, [0; 6]), KILL);
        }
    }

    #[test]
    fn another_architecture_and_x32_die() {
        let program = program(&[Rule::Any(0), Rule::Any(1)]).unwrap();
        // `AUDIT_ARCH_I386`, where 1 is `exit` and 0 is `restart_syscall`.
        assert_eq!(run(&program, 0x4000_0003, 1, [0; 6]), KILL);
        assert_eq!(run(&program, 0xc000_00b7, 0, [0; 6]), KILL);
        assert_eq!(run(&program, ARCH_X86_64, 0, [0; 6]), ALLOW);
        // The same call by its x32 number.
        assert_eq!(run(&program, ARCH_X86_64, X32, [0; 6]), KILL);
        assert_eq!(run(&program, ARCH_X86_64, X32 | 1, [0; 6]), KILL);
        assert_eq!(run(&program, ARCH_X86_64, u32::MAX, [0; 6]), KILL);
    }

    #[test]
    fn conditions_on_arguments() {
        let rules = [
            Rule::When(
                41,
                vec![
                    vec![Arg::Int(0, 2), Arg::Bits(1, !0o2004000, 1), Arg::Int(2, 6)],
                    vec![Arg::Int(0, 10), Arg::Bits(1, !0o2004000, 2)],
                ],
            ),
            Rule::When(44, vec![vec![Arg::Null(4)]]),
            Rule::Any(3),
        ];
        let call = |nr, a: &[u64]| {
            let mut args = [0u64; 6];
            args[..a.len()].copy_from_slice(a);
            act(&rules, nr, args)
        };
        assert_eq!(call(41, &[2, 1, 6]), ALLOW);
        assert_eq!(call(41, &[2, 1 | 0o2000000, 6]), ALLOW);
        assert_eq!(call(41, &[2, 1 | 0o2004000, 6]), ALLOW);
        assert_eq!(call(41, &[2, 1, 262]), KILL);
        assert_eq!(call(41, &[2, 2, 6]), KILL);
        assert_eq!(call(41, &[2, 3, 6]), KILL);
        assert_eq!(call(41, &[10, 2, 99]), ALLOW);
        assert_eq!(call(41, &[10, 1, 6]), KILL);
        assert_eq!(call(41, &[1, 1, 0]), KILL);
        assert_eq!(call(41, &[16, 3, 12]), KILL);
        // The kernel reads an `int`: bits above the low 32 change nothing there.
        assert_eq!(call(41, &[2 | 1 << 40, 1, 6]), ALLOW);
        // A pointer is null with all 64 bits.
        assert_eq!(call(44, &[5, 1, 1, 0, 0, 0]), ALLOW);
        assert_eq!(call(44, &[5, 1, 1, 0, 0, 16]), ALLOW);
        assert_eq!(call(44, &[5, 1, 1, 0, 0x7fff_0000_1000, 16]), KILL);
        assert_eq!(call(44, &[5, 1, 1, 0, 1 << 32, 16]), KILL);
        assert_eq!(call(44, &[5, 1, 1, 0, 1, 16]), KILL);
        // The line after a line with conditions still stands.
        assert_eq!(call(3, &[]), ALLOW);
        assert_eq!(call(42, &[]), KILL);
    }

    #[test]
    fn a_list_that_is_no_list() {
        assert!(program(&[Rule::Any(1), Rule::Absent(1)]).is_err());
        assert!(program(&[Rule::Any(-1)]).is_err());
        assert!(program(&[Rule::Any(X32 as i64)]).is_err());
        let many = vec![vec![Arg::Null(0); 30]; 3];
        assert!(program(&[Rule::When(1, many)]).is_err());
    }
}
