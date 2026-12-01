"""Package the Windows x64 icon and application manifest resources."""

from io import BytesIO
from pathlib import Path
from struct import pack, pack_into

from PIL import Image, ImageDraw, ImageOps


ROOT = Path(__file__).resolve().parents[1]
SIZES = (16, 20, 24, 32, 40, 48, 64, 96, 128, 256)
SCALE = 4
ART_SIZE = 256


def draw_mark():
    side = ART_SIZE * SCALE
    gradient = Image.linear_gradient("L").resize((side, side)).rotate(-35, expand=True)
    left = (gradient.width - side) // 2
    top = (gradient.height - side) // 2
    gradient = gradient.crop((left, top, left + side, top + side))
    mark = ImageOps.colorize(gradient, "#8061d4", "#432c88").convert("RGBA")
    mask = Image.new("L", (side, side))
    ImageDraw.Draw(mask).rounded_rectangle((6*SCALE, 6*SCALE, 250*SCALE, 250*SCALE), radius=57*SCALE, fill=255)
    mark.putalpha(mask)
    draw = ImageDraw.Draw(mark)

    def scale(points):
        return tuple(p * SCALE for p in points)

    def round_rect(box, radius, color):
        draw.rounded_rectangle(scale(box), radius=radius*SCALE, fill=color)

    corners = (
        ((51, 88), (51, 52), (88, 52)),
        ((168, 52), (205, 52), (205, 88)),
        ((51, 168), (51, 204), (88, 204)),
        ((168, 204), (205, 204), (205, 168)),
    )
    for corner in corners:
        line_color = "#fff5ff"
        draw.line([scale(point) for point in corner], fill=line_color, width=15*SCALE, joint="curve")
        for x, y in corner:
            draw.ellipse(scale((x-7, y-7, x+7, y+7)), fill=line_color)

    round_rect((83, 77, 174, 180), 18, "#f5edff")
    round_rect((102, 109, 155, 121), 6, "#6549a8")
    round_rect((102, 137, 148, 149), 6, "#6549a8")
    return mark


class ResourceSection:
    def __init__(self):
        self.data = bytearray()
        self.relocations = []

    def reserve(self, count):
        offset = len(self.data)
        self.data.extend(bytes(count))
        return offset

    def directory(self, count):
        offset = self.reserve(16 + 8*count)
        pack_into("<H", self.data, offset + 14, count)
        return offset

    def entry(self, directory, index, kind, target, subdirectory=False):
        pack_into("<II", self.data, directory + 16 + 8*index, kind,
                  target | (0x80000000 if subdirectory else 0))

    def resource(self, directory, index, kind, content):
        language = self.directory(1)
        leaf = self.reserve(16)
        self.entry(directory, index, kind, language, subdirectory=True)
        self.entry(language, 0, 0x0409, leaf)
        padding = (-len(self.data)) % 4
        self.data.extend(bytes(padding))
        data_rva = self.reserve(len(content))
        self.data[data_rva:] = content
        pack_into("<IIII", self.data, leaf, data_rva, len(content), 0, 0)
        self.relocations.append(pack("<IIH", leaf, 0, 3))

    def coff(self):
        raw_offset = 20 + 40
        reloc_offset = raw_offset + len(self.data)
        relocations = b"".join(self.relocations)
        symbol_offset = reloc_offset + len(relocations)
        header = pack("<HHIIIHH", 0x8664, 1, 0, symbol_offset, 1, 0, 0)
        section = pack("<8sIIIIIIHHI", b".rsrc", 0, 0, len(self.data), raw_offset,
                       reloc_offset, 0, len(self.relocations), 0, 0x40000040)
        symbol = pack("<8sIhHBB", b".rsrc", 0, 1, 0, 3, 0)
        return header + section + self.data + relocations + symbol + pack("<I", 4)


def main():
    image = draw_mark()
    section = ResourceSection()
    root = section.directory(3)
    icons = section.directory(len(SIZES))
    group = section.directory(1)
    manifest = section.directory(1)
    section.entry(root, 0, 3, icons, subdirectory=True)
    section.entry(root, 1, 14, group, subdirectory=True)
    section.entry(root, 2, 24, manifest, subdirectory=True)
    group_icon = bytearray(pack("<HHH", 0, 1, len(SIZES)))
    for index, size in enumerate(SIZES):
        output = BytesIO()
        image.resize((size, size), Image.Resampling.LANCZOS).save(output, format="PNG", optimize=True)
        png = output.getvalue()
        icon_id = index + 1
        section.resource(icons, index, icon_id, png)
        group_icon.extend(pack("<BBBBHHIH", size % 256, size % 256, 0, 0, 1, 32, len(png), icon_id))
        if size == ART_SIZE:
            (ROOT / "ui" / "app-icon.png").write_bytes(png)
    section.resource(group, 0, 1, group_icon)
    manifest_source = Path(__file__).with_name("PaddleOCR.manifest").read_bytes()
    section.resource(manifest, 0, 1, manifest_source)
    (ROOT / "app_icon_windows_amd64.syso").write_bytes(section.coff())


if __name__ == "__main__":
    main()
