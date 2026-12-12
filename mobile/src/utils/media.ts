import * as ImagePicker from 'expo-image-picker';
import * as ImageManipulator from 'expo-image-manipulator';

export interface PickedImageAttachment {
  name: string;
  mimeType: string;
  dataBase64: string;
  uri: string;
}

function normalizeJpegName(raw?: string | null): string {
  const base = (raw || '').trim();
  if (!base) return `screenshot_${Date.now()}.jpg`;
  if (/\.(jpe?g)$/i.test(base)) return base;
  if (/\.(heic|heif|png|webp|bmp|tiff?)$/i.test(base)) {
    return base.replace(/\.(heic|heif|png|webp|bmp|tiff?)$/i, '.jpg');
  }
  return `${base}.jpg`;
}

/**
 * Picks a screenshot/photo from mobile gallery and compresses it to <= 2MB JPEG so it fits
 * smoothly over E2EE mobile RPC without blocking UI or exceeding desktop/relay caps.
 */
export async function pickCompressedScreenshot(): Promise<PickedImageAttachment | null> {
  const perm = await ImagePicker.requestMediaLibraryPermissionsAsync();
  if (!perm.granted) {
    throw new Error('需要相册权限才能附带截图');
  }
  const res = await ImagePicker.launchImageLibraryAsync({
    mediaTypes: ['images'],
    quality: 0.85,
  });
  if (res.canceled || !res.assets?.length) return null;
  const asset = res.assets[0];
  const manip = await ImageManipulator.manipulateAsync(
    asset.uri,
    asset.width && asset.width > 1600 ? [{ resize: { width: 1600 } }] : [],
    { compress: 0.78, format: ImageManipulator.SaveFormat.JPEG, base64: true },
  );
  if (!manip.base64) throw new Error('读取图片失败');
  const approxBytes = Math.floor((manip.base64.length * 3) / 4);
  if (approxBytes > 2_000_000) {
    const smaller = await ImageManipulator.manipulateAsync(
      asset.uri,
      [{ resize: { width: 1080 } }],
      { compress: 0.62, format: ImageManipulator.SaveFormat.JPEG, base64: true },
    );
    if (!smaller.base64) throw new Error('压缩图片失败');
    return {
      name: normalizeJpegName(asset.fileName),
      mimeType: 'image/jpeg',
      dataBase64: smaller.base64,
      uri: smaller.uri,
    };
  }
  return {
    name: normalizeJpegName(asset.fileName),
    mimeType: 'image/jpeg',
    dataBase64: manip.base64,
    uri: manip.uri,
  };
}
