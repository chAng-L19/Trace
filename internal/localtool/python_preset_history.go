package localtool

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// Recognize published inline adapters by their repository-owned fields, never
// by tool name alone. Installation paths, disabled state and Env stay operator
// owned. This only isolates the saved source; it does not upgrade its behavior.
func publishedPythonPreset(m Manifest) bool {
	if m.Script != "" || len(m.Args) < 2 || m.Args[0] != "-c" {
		return false
	}
	var schema bytes.Buffer
	if json.Compact(&schema, m.InputSchema) != nil {
		return false
	}
	suffix, err := json.Marshal(m.Args[2:])
	if err != nil {
		return false
	}
	body := strings.ReplaceAll(m.Args[1], "\r\n", "\n")
	digest := sha256.Sum256([]byte(strings.Join([]string{m.Name, body, m.Description, schema.String(), m.GitHubURL, string(m.Mode), string(suffix)}, "\x00")))
	switch hex.EncodeToString(digest[:]) {
	case "cd82850f318f65abd4f2a278ebc34562ee6454db32c8b8c8c75fdb337dd0dbdd": // ea33852/capability-inventory
		return true
	case "f6df0bcea7150421709d1b455263cda7a925987ab82701eae5a9cbb4ed0ae24c": // ea33852/http-request
		return true
	case "f77539ac060bc3d1574d4d73a70e18838db0d96334c4f77ac02f7053dd5ce740": // ea33852/page-fetch
		return true
	case "0895cab3391e02edcfa983dd23b125c90bf184ac62dc1fc97992be6a50fb5d78": // ea33852/dns-resolve
		return true
	case "613ce940dfc97ac1b87b63971e6411df0c66a14ff1b52720f6cd84104426715e": // ea33852/port-probe
		return true
	case "9d2cd8f6396bef05e01d945a5d55d0128f60b22ce2c44595b3bad16e58b8bd52": // ea33852/binary-info
		return true
	case "97ad6f4c0b5a8e0423d51f3279c79a5d4e42f47442f2a0ec841e2d0048a623c8": // ea33852/strings
		return true
	case "a341e3a3c8e3fbd0c82c2efb1245d3e4949cad0266e0231fdd937f20b3807ecf": // ea33852/analysis
		return true
	case "08b2b0c49308f8cc240f653035126dab1fd07fc4a754c83c835109cd5aab3c69": // ea33852/code-search
		return true
	case "6f828b5f75ef8330262c42a2b71349cbb7271711ff750bcf0a055be58b0183dd": // ea33852/python-ast-audit
		return true
	case "360c31d6f9b43fb04980fbd87d0a39abf45d8d705093019063a3f20b8d88ba04": // ea33852/disassemble
		return true
	case "fcccd526115aad08ddde28e4dfb821f7c3fa5849277568e6e02fa5ca01df1b50": // ea33852/frida
		return true
	case "885658dbfdf43012246a760d0d514385a308bdd93134810e9938d9bfb82f38eb": // ea33852/cloakbrowser
		return true
	case "fc0fa198db3bfee9f03572d3d44a4b064fad36994c90ea74f4185393d84c6aaf": // 5d372d1/capability-inventory
		return true
	case "43881b2c66cca8a60e865307f69616d7a3831683900fa5e68fd0daaa1e4f8abd": // 5d372d1/http-request
		return true
	case "0c2cdc051d643d5c54fe4ed59c19812e768ed243d57e18a737d22ee0d45eb474": // 5d372d1/page-fetch
		return true
	case "42400cd89b1b5764daa1ebd0ee956179ccb5660197432f2b2a3ca5dd07248aea": // 5d372d1/dns-resolve
		return true
	case "2df515d93cb1892803a6ecc1955134a71b2fd65ff54fd4046a1f4be949952f89": // 5d372d1/port-probe
		return true
	case "d39a237d139abb6aa4e6cfbce92090ba9812aaa78c0cb9385a98fdeb50a91e9e": // 5d372d1/binary-info
		return true
	case "e4c9c49ade6a1e8bff5a3475cadf075a3866e670b987e89e0e78f6dc03a5d604": // 5d372d1/strings
		return true
	case "a69d5137e0bdc72829b160f4d8b461243c4bb1c49ff09fb7c918e8900ffec622": // 5d372d1/analysis
		return true
	case "b1ec0c930ba962ec77903b9092b035d02853422bbcbd32e4d41905279058f554": // 5d372d1/code-search
		return true
	case "c1ba23afe89264944a58d6aef912c7689248b38f019980d4a889a71adcc59c79": // 5d372d1/python-ast-audit
		return true
	case "7224867d23f3e0c2bf90ab009d707fe3e4a21462f9ffa1346bbd79f9e5e887f3": // 5d372d1/disassemble
		return true
	case "3e16cd93370c3934cef45ef20e07adf55a618c68146d01ce17a2a985a342acd6": // 5d372d1/frida
		return true
	case "cba4123060a1fc78850d1d14d25864736cbf20d79d01f70feb5abb84b4b06d3a": // 5d372d1/cloakbrowser, c920064/cloakbrowser, 63d0231/cloakbrowser
		return true
	case "2f8e6444f0105dedaf83c9fea5c91373d5303ed8e591aaf7a5dda38aa3824291": // 5d372d1/lightpanda, c920064/lightpanda, 63d0231/lightpanda
		return true
	case "9afad17f2efcc82475f84e90586d63a84348e4156a24a643e4f4db414d514e57": // c920064/capability-inventory
		return true
	case "d8108cdda9d68d308472eccea84d28460e7890fce30f3229438a5caa0ae18e26": // c920064/http-request
		return true
	case "60e95b84ba3198d77d9bb0ec6025a97119a6f0c7b89a8318d62dd35c1bcbd88a": // c920064/page-fetch
		return true
	case "630e57c2d0b269ebb7e725cfcf82b2333676d71fba0550f8995970f17e7265f3": // c920064/dns-resolve
		return true
	case "5029971964120973c3387af55b6d45241bc2fc6b012ab55100f15997bfb44c01": // c920064/port-probe
		return true
	case "cc8d696fa75421e4c0b20248f50489c2be9a43e81ff9102f436636428a47ae6f": // c920064/binary-info
		return true
	case "3bc922f35cca5f4aa4dd97dcbe366b60369d124264e0cacd32f6b427ceef96b8": // c920064/strings
		return true
	case "0e7480475ba164191297112361e5abf7abcead8cf76212ceed6dcf8f7759f795": // c920064/analysis
		return true
	case "d35bb550b962564f9c1283658835a220bea775e6ff54e9c854a1d053c5d06a4e": // c920064/code-search
		return true
	case "d32881c153b5829ff3907aa8706567694ecaf1bc342956e7aaf725c13ac5e57e": // c920064/python-ast-audit
		return true
	case "e48e7a8d92bb7f452ddebc27b401a6abeaa539d83b69d6152d2c5c279e00e059": // c920064/disassemble
		return true
	case "55f883b3f6de7d22a2061fabaab68329eb222e06292e764d89931aff379970c6": // c920064/frida
		return true
	case "d6423ce2b130ea442bf9a942e00f37ec15a5f803a3ca19b0320077d2c7039bcb": // 63d0231/capability-inventory
		return true
	case "9b7cb01bda84f03bceb12fc0356370158f8ebe6d3c4a5c90c34e9cf34127d1a8": // 63d0231/http-request
		return true
	case "f91abba6af092bf88533f90e480e1e7b61b858dfc0171ffcb72c800dd4b51a64": // 63d0231/page-fetch
		return true
	case "3ec5c4c92168d08a892a238fd8085352f83c4dec0951815839ca84daf7b35ed4": // 63d0231/dns-resolve
		return true
	case "519826d88f0d40272bbb3cd9e6c72859fc76d9bf830f088f5b85e8f03c2c94e2": // 63d0231/port-probe
		return true
	case "f9693d419ae64bcdb5cc6fe11a755122a405ea6f8cd7d5d157663441f284d6fd": // 63d0231/binary-info
		return true
	case "14eade50802bfe65748ddc3d8499c2d51d401335035821c63fea315e9c2a19c1": // 63d0231/strings
		return true
	case "227c40d0d2d05881e7ac054cecbba37855bf7851f8fffbe46c189007a30bff32": // 63d0231/analysis
		return true
	case "4b3c50ee2db3e7c27f0ef5662329411964d218927f44fe859f76af416a8c3b8d": // 63d0231/code-search
		return true
	case "772983e54133560366391d22164598be8f9754c2a9611326edd24f82be877cc0": // 63d0231/python-ast-audit
		return true
	case "2b72d874afd7c6b19ecc3b0940b1d8ce22cbf51487830ae52046bfe361d141eb": // 63d0231/disassemble
		return true
	case "38a9a382b137820350060bcb41286b0a6009f81f5ba624e7da975404f6038cc1": // 63d0231/frida
		return true
	default:
		return false
	}
}
