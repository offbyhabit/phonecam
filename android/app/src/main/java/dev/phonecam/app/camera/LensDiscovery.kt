package dev.phonecam.app.camera

import android.hardware.camera2.CameraCharacteristics
import android.hardware.camera2.CameraManager
import dev.phonecam.app.model.LensCandidate
import dev.phonecam.app.model.LensType

object LensDiscovery {
    fun discover(manager: CameraManager): Map<LensType, LensCandidate> {
        val rear = mutableListOf<Pair<String, Float>>()
        var front: Pair<String, Float>? = null

        for (id in manager.cameraIdList) {
            val chars = manager.getCameraCharacteristics(id)
            val facing = chars.get(CameraCharacteristics.LENS_FACING) ?: continue
            val focalLengths = chars.get(CameraCharacteristics.LENS_INFO_AVAILABLE_FOCAL_LENGTHS)
            val focal = focalLengths?.firstOrNull() ?: 4.0f

            if (facing == CameraCharacteristics.LENS_FACING_FRONT) {
                if (front == null) front = id to focal
            } else if (facing == CameraCharacteristics.LENS_FACING_BACK) {
                rear += id to focal
            }
        }

        val result = linkedMapOf<LensType, LensCandidate>()
        if (rear.isNotEmpty()) {
            val sortedRear = rear.sortedBy { it.second }
            // Main lens typically sits around ~4-6mm; smallest focal length < 3.2mm is ultra-wide,
            // largest > 6.5mm is telephoto.
            val main = sortedRear.minByOrNull { kotlin.math.abs(it.second - 4.7f) } ?: sortedRear.first()
            result[LensType.REAR_MAIN] = LensCandidate(LensType.REAR_MAIN, main.first, main.second)

            sortedRear.firstOrNull { it.first != main.first && it.second < main.second }?.let {
                result[LensType.ULTRA_WIDE] = LensCandidate(LensType.ULTRA_WIDE, it.first, it.second)
            }
            sortedRear.lastOrNull { it.first != main.first && it.second > main.second }?.let {
                result[LensType.TELEPHOTO] = LensCandidate(LensType.TELEPHOTO, it.first, it.second)
            }
        }
        front?.let {
            result[LensType.FRONT] = LensCandidate(LensType.FRONT, it.first, it.second)
        }
        return result
    }
}
