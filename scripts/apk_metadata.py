"""Read APK manifest metadata without Android SDK tools or modifying the APK."""
import json
import struct
import sys
import zipfile


def number(data, offset):
    value = data[offset]
    if value & 0x80:
        return ((value & 0x7F) << 8) | data[offset + 1], offset + 2
    return value, offset + 1


def manifest_metadata(path):
    with zipfile.ZipFile(path) as archive:
        entry = archive.getinfo("AndroidManifest.xml")
        if entry.file_size > 4 * 1024 * 1024:
            raise ValueError("APK manifest exceeds 4 MiB")
        data = archive.read(entry)
    if len(data) < 8 or struct.unpack_from("<H", data)[0] != 3:
        raise ValueError("Android binary manifest required")
    strings = []
    result = {}
    offset = 8
    while offset + 8 <= len(data):
        kind, header, size = struct.unpack_from("<HHI", data, offset)
        if size < header or size < 8 or offset + size > len(data):
            raise ValueError("Invalid manifest chunk")
        if kind == 1:
            count, _, flags, start, _ = struct.unpack_from("<IIIII", data, offset + 8)
            if count > 100000:
                raise ValueError("Manifest string pool too large")
            for index in range(count):
                position = offset + start + struct.unpack_from("<I", data, offset + header + index * 4)[0]
                if flags & 0x100:
                    _, position = number(data, position)
                    length, position = number(data, position)
                    value = data[position:position + length].decode("utf-8")
                else:
                    length = struct.unpack_from("<H", data, position)[0]
                    position += 2
                    if length & 0x8000:
                        length = ((length & 0x7FFF) << 16) | struct.unpack_from("<H", data, position)[0]
                        position += 2
                    value = data[position:position + length * 2].decode("utf-16-le")
                strings.append(value)
        elif kind == 0x102:
            _, name, attribute_start, attribute_size, attribute_count = struct.unpack_from("<IIHHH", data, offset + 16)
            element = strings[name]
            if element in ("manifest", "instrumentation"):
                for index in range(attribute_count):
                    position = offset + 16 + attribute_start + index * attribute_size
                    _, key, raw = struct.unpack_from("<III", data, position)
                    value_type = data[position + 15]
                    value_data = struct.unpack_from("<I", data, position + 16)[0]
                    value = strings[raw] if raw != 0xFFFFFFFF else strings[value_data] if value_type == 3 else value_data
                    key_name = strings[key]
                    if element == "manifest" and key_name in ("package", "versionCode", "versionName"):
                        result[key_name] = value
                    elif element == "instrumentation" and key_name in ("name", "targetPackage"):
                        result["instrumentation" + key_name[0].upper() + key_name[1:]] = value
        offset += size
    if "package" not in result:
        raise ValueError("APK package missing")
    return result


if __name__ == "__main__":
    print(json.dumps(manifest_metadata(sys.argv[1]), ensure_ascii=False))
