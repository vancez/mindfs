package antigravity

const (
	windowsCreateNewProcessGroup  = uint32(0x00000200)
	windowsCreateDefaultErrorMode = uint32(0x04000000)
	windowsCreateNoWindow         = uint32(0x08000000)
)

func windowsAntigravityProcessCreationFlags() uint32 {
	return windowsCreateNewProcessGroup | windowsCreateDefaultErrorMode | windowsCreateNoWindow
}
