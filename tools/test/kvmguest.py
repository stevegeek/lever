"""Run one tiny KVM guest and print what it computed: "guest says 4".

It needs only /dev/kvm and Python on x86_64, so a live test can prove that an
agent runs a VM without QEMU in its image. The guest is 9 bytes of real-mode
code: it adds 2 and 2, writes the digit to a port and halts.
"""
import ctypes
import fcntl
import mmap
import os
import struct

CREATE_VM, VCPU_MMAP_SIZE, CREATE_VCPU, RUN = 0xAE01, 0xAE04, 0xAE41, 0xAE80
SET_MEMORY, SET_REGS, GET_SREGS, SET_SREGS = 0x4020AE46, 0x4090AE82, 0x8138AE83, 0x4138AE84
EXIT_IO, EXIT_HLT = 2, 5
LOAD = 0x1000

# mov dx,0x3f8; add al,bl; add al,'0'; out dx,al; hlt
CODE = bytes([0xBA, 0xF8, 0x03, 0x00, 0xD8, 0x04, ord("0"), 0xEE, 0xF4])

kvm = os.open("/dev/kvm", os.O_RDWR | os.O_CLOEXEC)
vm = fcntl.ioctl(kvm, CREATE_VM, 0)
mem = mmap.mmap(-1, 0x1000, mmap.MAP_SHARED | mmap.MAP_ANONYMOUS)
mem[: len(CODE)] = CODE
addr = ctypes.addressof(ctypes.c_char.from_buffer(mem))
fcntl.ioctl(vm, SET_MEMORY, struct.pack("IIQQQ", 0, 0, LOAD, 0x1000, addr))
vcpu = fcntl.ioctl(vm, CREATE_VCPU, 0)
run = mmap.mmap(vcpu, fcntl.ioctl(kvm, VCPU_MMAP_SIZE, 0), mmap.MAP_SHARED)

sregs = bytearray(312)
fcntl.ioctl(vcpu, GET_SREGS, sregs)
struct.pack_into("Q", sregs, 0, 0)  # cs.base
struct.pack_into("H", sregs, 12, 0)  # cs.selector
fcntl.ioctl(vcpu, SET_SREGS, bytes(sregs))
regs = [2, 2] + [0] * 14 + [LOAD, 2]  # rax, rbx, ..., rip, rflags
fcntl.ioctl(vcpu, SET_REGS, struct.pack("18Q", *regs))

out = ""
while True:
    fcntl.ioctl(vcpu, RUN, 0)
    reason = struct.unpack_from("I", run, 8)[0]
    if reason == EXIT_HLT:
        break
    if reason != EXIT_IO:
        raise SystemExit("the guest stopped: exit reason %d" % reason)
    out += chr(run[struct.unpack_from("Q", run, 40)[0]])
print("guest says", out)
