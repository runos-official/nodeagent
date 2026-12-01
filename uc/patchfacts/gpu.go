package patchfacts

import (
	"fmt"
	"strconv"
	"strings"
)

// The GPU presence values of contract K1 (header H7). The field is never null:
// a probe that cannot decide reports GPUUnknown, and K2 treats unknown as a GPU
// node, so the probe fails closed.
const (
	GPUPresent = "present"
	GPUAbsent  = "absent"
	GPUUnknown = "unknown"
)

// The PCI base classes that the probe counts. The base class is the first byte
// of the three byte class code in the sysfs class file.
const (
	pciBaseClassDisplay     = 0x03
	pciBaseClassAccelerator = 0x12
)

// managementDisplayVendors are the PCI vendors whose DISPLAY devices are
// management or virtual video adapters, not GPUs. Nearly every server carries
// one (a BMC video adapter) and nearly every guest carries one (a virtual VGA
// adapter), so without this list nearly every node would read present and no
// node would get kernel security updates (finding 425).
//
// The list applies to base class 0x03 only. A processing accelerator (0x12)
// reads present whatever its vendor. A display device of any vendor that the
// list does not name reads present, so NVIDIA, AMD and Intel (also integrated
// graphics) read present. A missing entry therefore only keeps kernel packages
// out of automatic installs on that node; it never lets them in on a GPU node.
//
// Each name is from the public PCI ID list (pci-ids.ucw.cz, version
// 2026.11.30), except 0x1234, which is not in that list.
var managementDisplayVendors = map[uint16]string{
	0x102b: "Matrox",           // Matrox Electronics Systems Ltd.: MGA G200e/eW/eH/eR server BMC video
	0x1a03: "ASPEED",           // ASPEED Technology, Inc.: 2000 ASPEED Graphics Family, BMC video
	0x1234: "QEMU",             // the QEMU standard VGA, 1234:1111, per QEMU docs/specs/standard-vga.rst
	0x1b36: "Red Hat (QXL)",    // Red Hat, Inc.: 0100 QXL paravirtual graphic card
	0x1af4: "Red Hat (virtio)", // Red Hat, Inc.: 1050 Virtio 1.0 GPU
	0x1013: "Cirrus Logic",     // Cirrus Logic: 00b8 GD 5446, the QEMU cirrus adapter
	0x15ad: "VMware",           // VMware: 0405 SVGA II Adapter
	0x1414: "Microsoft",        // Microsoft Corporation: 5353 Hyper-V virtual VGA
}

// collectGPUPresence probes the PCI devices of the node. It reads files and
// runs no command.
//
//   - unknown: the device folder cannot be listed, a class file cannot be read
//     or parsed, or the vendor file of a display device cannot be read or
//     parsed. fieldErrors names the path.
//   - present: no read failed, and an accelerator exists, or a display device
//     whose vendor is not in managementDisplayVendors exists.
//   - absent: no read failed, and no such device exists.
//
// A read failure wins over a GPU found elsewhere, so the same tree always gives
// the same answer whatever order the folder lists it in.
func (c *Collector) collectGPUPresence(rec *Record) {
	result, reason := c.probeGPU()
	rec.GPUPresence = result
	if reason != "" {
		rec.noteFieldError("gpuPresence", reason)
	}
}

func (c *Collector) probeGPU() (string, string) {
	entries, err := c.readDir(pathPCIDevices)
	if err != nil {
		return GPUUnknown, fmt.Sprintf("cannot list %s: %v", pathPCIDevices, err)
	}
	present := false
	for _, e := range entries {
		// The entries are symbolic links to the device folders, so the probe
		// does not filter on the entry type.
		dir := pathPCIDevices + "/" + e.Name()
		class, err := c.readHexFile(dir+"/class", 0xffffff)
		if err != nil {
			return GPUUnknown, err.Error()
		}
		switch class >> 16 {
		case pciBaseClassAccelerator:
			present = true
		case pciBaseClassDisplay:
			vendor, err := c.readHexFile(dir+"/vendor", 0xffff)
			if err != nil {
				return GPUUnknown, err.Error()
			}
			if _, listed := managementDisplayVendors[uint16(vendor)]; !listed {
				present = true
			}
		}
	}
	if present {
		return GPUPresent, ""
	}
	return GPUAbsent, ""
}

// readHexFile reads a sysfs value such as "0x030000\n", which must not be
// larger than max.
func (c *Collector) readHexFile(path string, max uint64) (uint64, error) {
	b, err := c.readFile(path)
	if err != nil {
		return 0, fmt.Errorf("cannot read %s: %v", path, err)
	}
	text := strings.TrimSpace(string(b))
	digits, ok := strings.CutPrefix(text, "0x")
	if !ok || digits == "" {
		return 0, fmt.Errorf("%s holds %q, which is not a 0x hex value", path, text)
	}
	v, err := strconv.ParseUint(digits, 16, 64)
	if err != nil || v > max {
		return 0, fmt.Errorf("%s holds %q, which is not a 0x hex value of the expected size", path, text)
	}
	return v, nil
}
