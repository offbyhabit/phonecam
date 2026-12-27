package dev.phonecam.app.camera

import android.hardware.camera2.CameraCharacteristics
import android.hardware.camera2.CameraManager
import dev.phonecam.app.model.LensCandidate
import dev.phonecam.app.model.LensType

object LensDiscovery {
    fun discover(manager: CameraManager): Map<LensType, LensCandidate> {
        val rear = mutableListOf<Triple<String, Float, Int>>()
        var front: Triple<String, Float, Int>? = null

        for (id in manager.cameraIdList) {
            val chars = manager.getCameraCharacteristics(id)
            val facing = chars.get(CameraCharacteristics.LENS_FACING) ?: continue
            val focalLengths = chars.get(CameraCharacteristics.LENS_INFO_AVAILABLE_FOCAL_LENGTHS)
            val focal = focalLengths?.firstOrNull() ?: 4.0f
            val orientation = chars.get(CameraCharacteristics.SENSOR_ORIENTATION) ?: 90

            if (facing == CameraCharacteristics.LENS_FACING_FRONT) {
                if (front == null) front = Triple(id, focal, orientation)
            } else if (facing == CameraCharacteristics.LENS_FACING_BACK) {
                rear += Triple(id, focal, orientation)
            }
        }

        val result = linkedMapOf<LensType, LensCandidate>()
        if (rear.isNotEmpty()) {
            val sortedRear = rear.sortedBy { it.second }
            val main = sortedRear.minByOrNull { kotlin.math.abs(it.second - 4.7f) } ?: sortedRear.first()
            result[LensType.REAR_MAIN] = LensCandidate(LensType.REAR_MAIN, main.first, main.second, main.third)

            sortedRear.firstOrNull { it.first != main.first && it.second < main.second }?.let {
                result[LensType.ULTRA_WIDE] = LensCandidate(LensType.ULTRA_WIDE, it.first, it.second, it.third)
            }
            sortedRear.lastOrNull { it.first != main.first && it.second > main.second }?.let {
                result[LensType.TELEPHOTO] = LensCandidate(LensType.TELEPHOTO, it.first, it.second, it.third)
            }
        }
        front?.let {
            result[LensType.FRONT] = LensCandidate(LensType.FRONT, it.first, it.second, it.third)
        }
        return result
    }
}
