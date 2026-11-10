#include "byte_display.h"

namespace uniedit {
namespace {
/** Мнемоники C0 и C1 скопированы из repsC0/repsC1
 * third_party/scintilla/src/PositionCache.cxx:711-723 (Scintilla 5.6.9): Browse и панель
 * результатов обозначают управляющие символы так же, как Scintilla в режиме Edit. */
const char *const repsC0[] = {
    "NUL", "SOH", "STX", "ETX", "EOT", "ENQ", "ACK", "BEL",
    "BS", "HT", "LF", "VT", "FF", "CR", "SO", "SI",
    "DLE", "DC1", "DC2", "DC3", "DC4", "NAK", "SYN", "ETB",
    "CAN", "EM", "SUB", "ESC", "FS", "GS", "RS", "US"
};
const char *const repsC1[] = {
    "PAD", "HOP", "BPH", "NBH", "IND", "NEL", "SSA", "ESA",
    "HTS", "HTJ", "VTS", "PLD", "PLU", "RI", "SS2", "SS3",
    "DCS", "PU1", "PU2", "STS", "CCH", "MW", "SPA", "EPA",
    "SOS", "SGCI", "SCI", "CSI", "ST", "OSC", "PM", "APC"
};

/** decode разбирает первую единицу по правилам Go utf8.DecodeRune: диапазон второго
 * байта зависит от ведущего (E0, ED, F0, F4), неполная последовательность недопустима.
 * @param bytes Непустой заимствованный остаток. @param size Число доступных байтов.
 * @param rune Получает скалярное значение корректной последовательности.
 * @return Длина корректной последовательности либо 0 для недопустимого байта. */
int decode(const unsigned char *bytes, qsizetype size, char32_t &rune) {
    const auto lead = bytes[0];
    if (lead < 0x80) {
        rune = lead;
        return 1;
    }
    int width = 0;
    unsigned char low = 0x80, high = 0xbf;
    if (lead >= 0xc2 && lead <= 0xdf)
        width = 2;
    else if (lead >= 0xe0 && lead <= 0xef) {
        width = 3;
        if (lead == 0xe0)
            low = 0xa0;
        if (lead == 0xed)
            high = 0x9f;
    } else if (lead >= 0xf0 && lead <= 0xf4) {
        width = 4;
        if (lead == 0xf0)
            low = 0x90;
        if (lead == 0xf4)
            high = 0x8f;
    } else
        return 0;
    if (size < width || bytes[1] < low || bytes[1] > high)
        return 0;
    rune = lead & (0xff >> (width + 1));
    for (int index = 1; index < width; ++index) {
        if (index > 1 && (bytes[index] & 0xc0) != 0x80)
            return 0;
        rune = (rune << 6) | (bytes[index] & 0x3f);
    }
    return width;
}

/** mnemonic возвращает обозначение управляющего символа либо nullptr для обычного. */
const char *mnemonic(char32_t rune) {
    if (rune < 0x20 && rune != '\t')
        return repsC0[rune];
    if (rune == 0x7f)
        return "DEL";
    if (rune >= 0x80 && rune < 0xa0)
        return repsC1[rune - 0x80];
    if (rune == 0x2028)
        return "LS";
    if (rune == 0x2029)
        return "PS";
    return nullptr;
}
} // namespace

ByteDisplay displayBytes(const QByteArray &bytes) {
    ByteDisplay result;
    result.text.reserve(bytes.size());
    result.utf16.assign(size_t(bytes.size()) + 1, -1);
    const auto *data = reinterpret_cast<const unsigned char *>(bytes.constData());
    qsizetype at = 0;
    while (at < bytes.size()) {
        result.utf16[size_t(at)] = int(result.text.size());
        char32_t rune = 0;
        const int width = decode(data + at, bytes.size() - at, rune);
        const int start = int(result.text.size());
        if (!width) {
            // Как Hexits в PositionCache.cxx:737-743: "x" и две прописные шестнадцатеричные цифры.
            const char hex[] = {'x', "0123456789ABCDEF"[data[at] >> 4],
                                "0123456789ABCDEF"[data[at] & 15], 0};
            result.text += QLatin1StringView(hex);
            result.blobs.append({start, int(result.text.size())});
            ++at;
            continue;
        }
        if (const char *name = mnemonic(rune)) {
            result.text += QLatin1StringView(name);
            result.blobs.append({start, int(result.text.size())});
        } else
            result.text += QStringView(QChar::fromUcs4(rune));
        at += width;
    }
    result.utf16[size_t(bytes.size())] = int(result.text.size());
    return result;
}

int unitStart(const QByteArray &bytes, int offset) {
    if (offset >= bytes.size())
        return offset;
    const auto *data = reinterpret_cast<const unsigned char *>(bytes.constData());
    // Внутренние байты корректной последовательности — всегда байты продолжения, поэтому
    // её начало не дальше трёх байтов назад; иначе offset — отдельная единица.
    for (int start = offset; start >= 0 && offset - start < 4; --start) {
        if ((data[start] & 0xc0) == 0x80)
            continue;
        char32_t rune = 0;
        const int width = start < offset ? decode(data + start, bytes.size() - start, rune) : 0;
        return start + width > offset ? start : offset;
    }
    return offset;
}
} // namespace uniedit
